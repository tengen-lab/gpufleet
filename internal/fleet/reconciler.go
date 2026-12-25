package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tengen-lab/gpufleet/internal/autodl"
	"github.com/tengen-lab/gpufleet/internal/colab"
	"github.com/tengen-lab/gpufleet/internal/config"
	"github.com/tengen-lab/gpufleet/internal/tailscale"
)

// ColabBackend defines the subset of official `colab` CLI calls used by the coordinator.
type ColabBackend interface {
	Usage(ctx context.Context) (colab.UsageInfo, error)
	Sessions(ctx context.Context) ([]colab.SessionInfo, error)
	CreateSession(ctx context.Context, req colab.CreateSessionRequest) (colab.SessionInfo, error)
	AdoptOrphanSession(ctx context.Context, sessionName string, allowedGPUs []string) (*colab.SessionInfo, error)
	ListDir(ctx context.Context, sessionName, remotePath string) (string, error)
	ExecCode(ctx context.Context, sessionName, pythonCode string, timeoutSec int) (string, error)
	StopSession(ctx context.Context, sessionName string) error
}

// AutoDLBackend defines AutoDL OpenAPI operations used by the coordinator.
type AutoDLBackend interface {
	Configured() bool
	GetWalletBalance(ctx context.Context) (autodl.WalletBalance, error)
	ListAllInstancesPro(ctx context.Context) ([]autodl.InstanceProSummary, error)
	GetInstanceProSnapshot(ctx context.Context, instanceUUID string) (autodl.InstanceProSnapshot, error)
	CreateInstancePro(ctx context.Context, req autodl.CreateInstanceProRequest) (string, error)
	PowerOnInstancePro(ctx context.Context, instanceUUID, startCommand string) (autodl.PowerOnResponse, error)
	PowerOffInstancePro(ctx context.Context, instanceUUID string) error
	SafeReleaseInstancePro(ctx context.Context, instanceUUID string, pollInterval time.Duration, onStep func(step string)) ([]string, error)
	ScanRegionsStock(ctx context.Context, regions []string, baseFilter autodl.RegionGPUStockRequest) ([]autodl.GPUStockItem, error)
}

// TailscaleBackend defines Tailscale OAuth v2 control-plane calls used by the coordinator.
type TailscaleBackend interface {
	Configured() bool
	MintAuthKey(ctx context.Context, req tailscale.MintKeyRequest) (tailscale.MintedKey, error)
	ListDevices(ctx context.Context) ([]tailscale.Device, error)
	DeleteDevice(ctx context.Context, deviceID string) error
}

type persistedState struct {
	Slots []SlotSpec      `json:"slots"`
	Nodes map[string]Node `json:"nodes"`
}

// Service owns multi-provider node discovery, slot waterfall reconciliation, keepalive supervision, and SSE events.
type Service struct {
	cfg           config.Config
	demoMode      bool
	colabCLI      ColabBackend
	keepalive     *colab.KeepaliveSupervisor
	window        *colab.WindowScheduler
	reauth        *colab.ReauthManager
	autodl        AutoDLBackend
	tailscale     TailscaleBackend
	events        *EventBus
	nowFn         func() time.Time
	post503WaitFn func(context.Context, time.Duration) error
	startedAt     time.Time

	mu                 sync.RWMutex
	nodes              map[string]*Node
	slots              []SlotSpec
	demoOverviewColab  ColabOverview
	demoOverviewAutoDL AutoDLOverview
	demoStock          []StockEntry
	demoProbes         []ColabProbeEntry
	nextDemoSeq        int64
}

// ServiceDeps wires live or mock provider backends into Service.
type ServiceDeps struct {
	Config      config.Config
	DemoMode    bool
	Colab       ColabBackend
	ColabReauth *colab.ReauthManager
	AutoDL      AutoDLBackend
	Tailscale   TailscaleBackend
	NowFunc     func() time.Time
	Post503Wait func(context.Context, time.Duration) error
}

// NewService constructs a Service, loads persisted state, or initializes interactive demo state if DemoMode is enabled.
func NewService(deps ServiceDeps) *Service {
	nowFn := deps.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	waitFn := deps.Post503Wait
	if waitFn == nil {
		waitFn = sleepWithContext
	}
	s := &Service{
		cfg:           deps.Config,
		demoMode:      deps.DemoMode,
		colabCLI:      deps.Colab,
		window:        colab.NewWindowScheduler(deps.Config.Colab.PacingGridSec),
		reauth:        deps.ColabReauth,
		autodl:        deps.AutoDL,
		tailscale:     deps.Tailscale,
		events:        NewEventBus(500),
		nowFn:         nowFn,
		post503WaitFn: waitFn,
		startedAt:     nowFn(),
		nodes:         make(map[string]*Node),
		slots:         make([]SlotSpec, 0, len(deps.Config.Slots)),
	}
	if s.colabCLI != nil {
		s.keepalive = colab.NewKeepaliveSupervisor(s.colabCLI, colab.KeepaliveConfig{
			LSInterval:            time.Duration(deps.Config.Colab.KeepaliveLSInterval) * time.Second,
			ExecInterval:          time.Duration(deps.Config.Colab.KeepaliveExecInterval) * time.Second,
			DegradedRetryInterval: 30 * time.Second,
			LostConfirmations:     deps.Config.Colab.LostConfirmations,
		})
		if s.reauth == nil {
			if rc, ok := s.colabCLI.(colab.ReauthUsageClient); ok {
				s.reauth = colab.NewReauthManager(rc, s.window)
			}
		}
	}
	for _, sl := range deps.Config.Slots {
		cands := make([]CandidateSpec, len(sl.Candidates))
		for i, c := range sl.Candidates {
			cands[i] = CandidateSpec{
				Provider:     c.Provider,
				GPU:          c.GPU,
				Region:       c.Region,
				HighMem:      c.HighMem,
				MaxPriceYuan: c.MaxPriceYuan,
				ImageUUID:    c.ImageUUID,
			}
		}
		s.slots = append(s.slots, SlotSpec{
			ID:                sl.ID,
			Role:              sl.Role,
			Priority:          sl.Priority,
			ReserveColabQuota: sl.ReserveColabQuota,
			TargetCount:       max(1, sl.TargetCount),
			Candidates:        cands,
			JoinTailscale:     sl.JoinTailscale,
			KeepaliveEnabled:  sl.KeepaliveEnabled,
			AssignedNodeIDs:   []string{},
			State:             "hunting",
		})
	}

	if deps.DemoMode {
		seedDemoData(s)
	} else {
		_ = s.loadState()
	}
	return s
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (s *Service) providers() (AutoDLBackend, TailscaleBackend) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.autodl, s.tailscale
}

// DemoMode reports whether Service runs in synthetic demo mode.
func (s *Service) DemoMode() bool { return s.demoMode }

// UptimeSeconds returns elapsed runtime since control-plane startup.
func (s *Service) UptimeSeconds() int64 {
	return int64(s.nowFn().Sub(s.startedAt).Seconds())
}

// Events returns the underlying SSE EventBus.
func (s *Service) Events() *EventBus { return s.events }

func (s *Service) saveState() {
	if s.demoMode || strings.TrimSpace(s.cfg.StateFile) == "" {
		return
	}
	s.mu.RLock()
	st := persistedState{
		Slots: cloneSliceNonNil(s.slots),
		Nodes: make(map[string]Node, len(s.nodes)),
	}
	for k, n := range s.nodes {
		if n != nil {
			st.Nodes[k] = *n
		}
	}
	s.mu.RUnlock()

	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	dir := filepath.Dir(s.cfg.StateFile)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	tmp := s.cfg.StateFile + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err == nil {
		_ = os.Rename(tmp, s.cfg.StateFile)
	}
}

func (s *Service) loadState() error {
	if strings.TrimSpace(s.cfg.StateFile) == "" {
		return nil
	}
	raw, err := os.ReadFile(s.cfg.StateFile)
	if err != nil {
		return err
	}
	var st persistedState
	if err := json.Unmarshal(raw, &st); err != nil {
		return err
	}
	s.mu.Lock()
	if len(s.slots) == 0 && len(st.Slots) > 0 {
		for i := range st.Slots {
			st.Slots[i].Candidates = nonNilSlice(st.Slots[i].Candidates)
			st.Slots[i].AssignedNodeIDs = nonNilSlice(st.Slots[i].AssignedNodeIDs)
		}
		s.slots = st.Slots
	}
	for k, n := range st.Nodes {
		cp := n
		s.nodes[k] = &cp
	}
	s.mu.Unlock()
	return nil
}

// Overview returns aggregated quotas, burn rates, and node telemetry matching /api/v1/overview.
func (s *Service) Overview(ctx context.Context) Overview {
	s.mu.RLock()
	nodesCopy := make([]Node, 0, len(s.nodes))
	for _, n := range s.nodes {
		if n != nil {
			nodesCopy = append(nodesCopy, *n)
		}
	}
	slotsCopy := append([]SlotSpec(nil), s.slots...)
	demoColab := s.demoOverviewColab
	demoAutoDL := s.demoOverviewAutoDL
	s.mu.RUnlock()

	ov := Overview{
		UpdatedAt: utcISO(s.nowFn()),
		DemoMode:  s.demoMode,
	}

	if s.demoMode {
		ov.Colab = demoColab
		ov.AutoDL = demoAutoDL
		ov.Tailscale = TailOverview{
			Channel:    "oauth-v2+userspace",
			Configured: true,
			Tailnet:    "-",
		}
	} else {
		ad, ts := s.providers()
		winIdx, nextWin, tripped, tripReason, _ := s.window.Status()
		authExp, authMsg := s.window.AuthStatus()
		authState := "ok"
		if s.colabCLI == nil {
			authState = "unconfigured"
		} else if s.reauth != nil {
			st := s.reauth.Status()
			authState = st.Status
			if st.Message != "" {
				authMsg = st.Message
			}
		} else if authExp {
			authState = "expired"
		}
		reservedCnt := 0
		for _, sl := range slotsCopy {
			if sl.ReserveColabQuota {
				reservedCnt++
			}
		}
		nextWinStr := ""
		if !nextWin.IsZero() {
			nextWinStr = utcISO(nextWin)
		}
		colabChannel := "colab-cli"
		if ch, ok := s.colabCLI.(interface{ ChannelName() string }); ok && ch.ChannelName() != "" {
			colabChannel = ch.ChannelName()
		}
		ov.Colab = ColabOverview{
			Channel:               colabChannel,
			Configured:            s.colabCLI != nil,
			AuthStatus:            authState,
			AuthMessage:           authMsg,
			MaxActiveSessions:     max(1, s.cfg.Colab.MaxActiveSessions),
			ReservedSlots:         reservedCnt,
			CircuitBreakerTripped: tripped,
			CircuitBreakerReason:  tripReason,
			WindowIndex:           winIdx,
			NextWindowAt:          nextWinStr,
			PacingGridSec:         max(60, s.cfg.Colab.PacingGridSec),
			MinProbeGapSec:        max(1, s.cfg.Colab.MinProbeGapSec),
		}
		if s.colabCLI != nil {
			if usage, err := s.colabCLI.Usage(ctx); err == nil {
				ov.Colab.BalanceCU = usage.BalanceCU
				ov.Colab.RateCUPerHr = usage.RateCUPerHr
				ov.Colab.ActiveAssignments = usage.ActiveAssignments
				if s.reauth != nil {
					s.reauth.MarkHealthy()
				} else {
					s.window.ClearAuthExpired()
				}
				if ov.Colab.AuthStatus != "awaiting_code" {
					ov.Colab.AuthStatus = "ok"
					ov.Colab.AuthMessage = ""
				}
			} else if errors.Is(err, colab.ErrAuthExpired) {
				s.handleColabAuthExpired(err)
				ov.Colab.AuthStatus = "expired"
				ov.Colab.AuthMessage = err.Error()
			}
		}

		ov.AutoDL = AutoDLOverview{
			Channel:    "openapi",
			Configured: ad != nil && ad.Configured(),
		}
		if ov.AutoDL.Configured {
			if bal, err := ad.GetWalletBalance(ctx); err == nil {
				ov.AutoDL.AvailableYuan = bal.AvailableYuan()
				ov.AutoDL.AssetsMilliYuan = bal.Assets
				ov.AutoDL.BlockedMilliYuan = bal.BlockedAsset
				ov.AutoDL.VoucherYuan = bal.VoucherYuan()
			}
		}

		s.mu.RLock()
		tailnet := s.cfg.Tailscale.Tailnet
		s.mu.RUnlock()
		ov.Tailscale = TailOverview{
			Channel:    "oauth-v2+userspace",
			Configured: ts != nil && ts.Configured(),
			Tailnet:    tailnet,
		}
	}

	var onlineNodes, healthyKA, tailOnline, totalVRAM, autoDLActive int
	var cnyPerHr, cuPerHr float64
	for _, n := range nodesCopy {
		if n.Status == "running" || n.Status == "starting" {
			onlineNodes++
			totalVRAM += n.VRAMGB
			if n.Currency == "CNY" {
				cnyPerHr += n.CostPerHour
			} else if n.Currency == "CU" {
				cuPerHr += n.CostPerHour
			}
			if n.Provider == "autodl" {
				autoDLActive++
			}
		}
		if n.Keepalive.Enabled && n.Keepalive.State == "OK" {
			healthyKA++
		}
		if n.Tailscale.Enabled && n.Tailscale.Online {
			tailOnline++
		}
	}
	satisfied := 0
	for _, sl := range slotsCopy {
		if sl.State == "satisfied" {
			satisfied++
		}
	}
	if !s.demoMode && ov.Colab.RateCUPerHr > 0 {
		cuPerHr = ov.Colab.RateCUPerHr
	}
	ov.AutoDL.ActiveInstances = autoDLActive
	ov.Tailscale.OnlineGPUDevices = tailOnline
	ov.BurnRate = BurnRateSummary{
		CNYPerHour:     cnyPerHr,
		ColabCUPerHour: cuPerHr,
	}
	ov.Counts = CountsSummary{
		OnlineNodes:       onlineNodes,
		TotalNodes:        len(nodesCopy),
		DesiredSlots:      len(slotsCopy),
		SatisfiedSlots:    satisfied,
		HealthyKeepalives: healthyKA,
		TailnetOnline:     tailOnline,
		TotalVRAMGB:       totalVRAM,
	}
	return ov
}

// Nodes returns sorted active/tracked nodes across providers, syncing live state when configured.
func (s *Service) Nodes(ctx context.Context) []Node {
	if !s.demoMode {
		_ = s.syncLiveNodes(ctx)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Node, 0, len(s.nodes))
	for _, n := range s.nodes {
		if n != nil {
			out = append(out, *n)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// NodeByID looks up a single tracked or live node by its canonical fleet ID.
func (s *Service) NodeByID(ctx context.Context, id string) (Node, bool) {
	nodes := s.Nodes(ctx)
	for _, n := range nodes {
		if n.ID == id {
			return n, true
		}
	}
	return Node{}, false
}

func (s *Service) handleColabAuthExpired(err error) {
	if err == nil {
		return
	}
	if s.reauth != nil {
		s.reauth.SyncFromError(err)
	} else {
		s.window.MarkAuthExpired(err.Error())
	}
	s.events.Publish("colab_auth_expired", "colab", "", "", "error", "Colab CLI OAuth credentials expired or missing", err.Error())
}

func (s *Service) syncLiveNodes(ctx context.Context) error {
	ad, ts := s.providers()
	var tsByHostname map[string]tailscale.Device
	if ts != nil && ts.Configured() {
		if devs, err := ts.ListDevices(ctx); err == nil {
			tsByHostname = make(map[string]tailscale.Device, len(devs))
			for _, d := range devs {
				tsByHostname[strings.ToLower(d.Hostname)] = d
			}
		}
	}

	if s.colabCLI != nil {
		if sessions, err := s.colabCLI.Sessions(ctx); err == nil {
			kaAll := map[string]colab.KeepaliveState{}
			if s.keepalive != nil {
				kaAll = s.keepalive.AllSnapshots()
			}
			s.mu.Lock()
			for _, cs := range sessions {
				id := "colab:" + cs.Name
				if cs.Orphan {
					id = "colab:orphan:" + cs.Endpoint
				}
				n, ok := s.nodes[id]
				if !ok {
					n = &Node{
						ID:        id,
						Name:      cs.Name,
						Provider:  "colab",
						Role:      "worker",
						Currency:  "CU",
						CreatedAt: utcISO(s.nowFn()),
					}
					s.nodes[id] = n
				}
				n.ProviderID = cs.Endpoint
				n.Status = "running"
				n.GPUModel = "Colab " + cs.Hardware
				n.GPUCount = 1
				n.VRAMGB = estimateColabVRAM(cs.Hardware)
				n.Region = "colab-managed"
				n.MachineShape = cs.MachineShape
				if ks, hasKA := kaAll[cs.Name]; hasKA {
					n.Keepalive = KeepaliveNodeState{
						Enabled:             true,
						State:               ks.State,
						LSOKCount:           ks.LSOKCount,
						ExecOKCount:         ks.ExecOKCount,
						ConsecutiveFailures: ks.ConsecutiveFailures,
						LostStreak:          ks.LostStreak,
						LastError:           ks.LastError,
					}
					if !ks.LastLSAt.IsZero() {
						n.Keepalive.LastLSAt = utcISO(ks.LastLSAt)
					}
					if !ks.LastExecAt.IsZero() {
						n.Keepalive.LastExecAt = utcISO(ks.LastExecAt)
					}
				}
				if tsByHostname != nil && n.Tailscale.Hostname != "" {
					if dev, found := tsByHostname[strings.ToLower(n.Tailscale.Hostname)]; found {
						n.Tailscale.IP = dev.PrimaryIPv4()
						n.Tailscale.DeviceID = dev.ID
						n.Tailscale.Online = dev.ConnectedToCP
						n.Tailscale.LastSeenAt = dev.LastSeen
					}
				}
			}
			s.mu.Unlock()
		}
	}

	if ad != nil && ad.Configured() {
		if instances, err := ad.ListAllInstancesPro(ctx); err == nil {
			s.mu.Lock()
			for _, inst := range instances {
				id := "autodl:" + inst.UUID
				n, ok := s.nodes[id]
				if !ok {
					n = &Node{
						ID:       id,
						Name:     inst.Name,
						Provider: "autodl",
						Role:     "worker",
						Currency: "CNY",
					}
					s.nodes[id] = n
				}
				n.ProviderID = inst.UUID
				if n.Name == "" {
					n.Name = inst.UUID
				}
				n.Status = inst.Status
				if inst.SnapshotGPUAliasName != "" {
					n.GPUModel = inst.SnapshotGPUAliasName
				} else if n.GPUModel == "" {
					n.GPUModel = inst.GPUSpecUUID
				}
				n.GPUCount = max(1, inst.ReqGPUAmount)
				n.VRAMGB = autodl.VRAMHintGB(inst.GPUSpecUUID) * n.GPUCount
				n.Region = inst.RegionSign
				n.MachineShape = inst.GPUSpecUUID
				if inst.PaygPrice > 0 {
					n.CostPerHour = float64(inst.PaygPrice) / 1000.0
				}
				if inst.CreatedAt != "" {
					n.CreatedAt = inst.CreatedAt
				}
				if tsByHostname != nil && n.Tailscale.Hostname != "" {
					if dev, found := tsByHostname[strings.ToLower(n.Tailscale.Hostname)]; found {
						n.Tailscale.IP = dev.PrimaryIPv4()
						n.Tailscale.DeviceID = dev.ID
						n.Tailscale.Online = dev.ConnectedToCP
						n.Tailscale.LastSeenAt = dev.LastSeen
					}
				}
			}
			s.mu.Unlock()
		}
	}
	return nil
}

// PoolsStock returns multi-region AutoDL stock + Colab CLI probe history.
func (s *Service) PoolsStock(ctx context.Context, regions []string) (PoolsStockResponse, error) {
	nowStr := utcISO(s.nowFn())
	if s.demoMode {
		s.mu.RLock()
		stock := cloneSliceNonNil(s.demoStock)
		probes := cloneSliceNonNil(s.demoProbes)
		s.mu.RUnlock()
		if len(regions) > 0 {
			allow := make(map[string]bool, len(regions))
			for _, r := range regions {
				allow[strings.TrimSpace(r)] = true
			}
			filtered := make([]StockEntry, 0, len(stock))
			for _, it := range stock {
				if allow[it.Region] {
					filtered = append(filtered, it)
				}
			}
			stock = filtered
		}
		return PoolsStockResponse{
			CheckedAt:   nowStr,
			AutoDLStock: stock,
			ColabProbes: probes,
		}, nil
	}

	ad, _ := s.providers()
	outAutoDL := make([]StockEntry, 0)
	if ad != nil && ad.Configured() {
		if len(regions) == 0 {
			regions = s.cfg.AutoDL.DefaultRegions
		}
		items, err := ad.ScanRegionsStock(ctx, regions, autodl.RegionGPUStockRequest{})
		if err != nil {
			return PoolsStockResponse{}, err
		}
		for _, it := range items {
			outAutoDL = append(outAutoDL, StockEntry{
				Region:       it.Region,
				GPUModel:     it.GPUModel,
				SpecUUIDHint: it.SpecUUIDHint,
				IdleGPUs:     it.IdleGPUs,
				TotalGPUs:    it.TotalGPUs,
				ChipCorp:     it.ChipCorp,
				CPUArch:      it.CPUArch,
				CheckedAt:    nowStr,
			})
		}
	}

	_, _, _, _, rawProbes := s.window.Status()
	probes := make([]ColabProbeEntry, 0, len(rawProbes))
	for _, p := range rawProbes {
		probes = append(probes, ColabProbeEntry{
			GPU:         p.GPU,
			HighMem:     p.HighMem,
			LastProbeAt: utcISO(p.LastProbeAt),
			LastOutcome: p.LastOutcome,
			ElapsedMS:   p.ElapsedMS,
		})
	}
	return PoolsStockResponse{
		CheckedAt:   nowStr,
		AutoDLStock: outAutoDL,
		ColabProbes: probes,
	}, nil
}

// Slots returns a snapshot of desired compute slots.
func (s *Service) Slots() []SlotSpec {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]SlotSpec, len(s.slots))
	copy(out, s.slots)
	for i := range out {
		out[i].Candidates = cloneSliceNonNil(out[i].Candidates)
		out[i].AssignedNodeIDs = cloneSliceNonNil(out[i].AssignedNodeIDs)
	}
	return out
}

// PutSlots replaces desired slot specs atomically.
func (s *Service) PutSlots(slots []SlotSpec) []SlotSpec {
	s.mu.Lock()
	s.slots = make([]SlotSpec, len(slots))
	for i, sl := range slots {
		if sl.TargetCount <= 0 {
			sl.TargetCount = 1
		}
		sl.Candidates = nonNilSlice(sl.Candidates)
		sl.AssignedNodeIDs = nonNilSlice(sl.AssignedNodeIDs)
		if sl.State == "" {
			sl.State = "hunting"
		}
		s.slots[i] = sl
	}
	out := cloneSliceNonNil(s.slots)
	s.mu.Unlock()
	s.saveState()
	s.events.Publish("slots_updated", "system", "", "", "info", fmt.Sprintf("Updated %d desired slot definitions", len(out)), "")
	return out
}

// TailscaleDevices lists live Tailnet nodes for the mesh topology view.
func (s *Service) TailscaleDevices(ctx context.Context) ([]TailscaleDeviceView, error) {
	if s.demoMode {
		s.mu.RLock()
		defer s.mu.RUnlock()
		out := make([]TailscaleDeviceView, 0)
		for _, n := range s.nodes {
			if n != nil && n.Tailscale.Enabled {
				out = append(out, TailscaleDeviceView{
					ID:            n.Tailscale.DeviceID,
					NodeID:        n.ID,
					Name:          n.Tailscale.Hostname,
					Hostname:      n.Tailscale.Hostname,
					IP:            n.Tailscale.IP,
					Addresses:     []string{n.Tailscale.IP},
					Tags:          []string{"tag:homelab"},
					Authorized:    true,
					Ephemeral:     true,
					Online:        n.Tailscale.Online,
					LastSeen:      n.Tailscale.LastSeenAt,
					ClientVersion: "1.82.0",
				})
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Hostname < out[j].Hostname })
		return out, nil
	}
	_, ts := s.providers()
	if ts == nil || !ts.Configured() {
		return []TailscaleDeviceView{}, nil
	}
	devs, err := ts.ListDevices(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]TailscaleDeviceView, 0, len(devs))
	for _, d := range devs {
		out = append(out, TailscaleDeviceView{
			ID:            d.ID,
			NodeID:        d.NodeID,
			Name:          d.Name,
			Hostname:      d.Hostname,
			IP:            d.PrimaryIPv4(),
			Addresses:     nonNilSlice(d.Addresses),
			Tags:          nonNilSlice(d.Tags),
			Authorized:    d.Authorized,
			Ephemeral:     d.IsEphemeral,
			Online:        d.ConnectedToCP,
			LastSeen:      d.LastSeen,
			ClientVersion: d.ClientVersion,
		})
	}
	return out, nil
}

// ProvidersAuthStatus inspects Colab CLI OAuth, AutoDL OpenAPI token, and Tailscale OAuth configuration health.
func (s *Service) ProvidersAuthStatus(ctx context.Context) ProvidersAuthResponse {
	if s.demoMode {
		s.mu.RLock()
		col := s.demoOverviewColab
		ad := s.demoOverviewAutoDL
		s.mu.RUnlock()
		return ProvidersAuthResponse{
			Colab: colab.ReauthStatus{
				Status:   col.AuthStatus,
				AuthMode: "oauth2",
				Message:  col.AuthMessage,
			},
			AutoDL: AutoDLAuthView{
				Status:        "ok",
				Configured:    ad.Configured,
				AvailableYuan: ad.AvailableYuan,
			},
			Tailscale: TailscaleAuthView{
				Status:     "ok",
				Configured: true,
				Tailnet:    "-",
			},
		}
	}

	ad, ts := s.providers()
	res := ProvidersAuthResponse{}

	if s.colabCLI == nil {
		res.Colab = colab.ReauthStatus{Status: "unconfigured"}
	} else {
		if s.reauth != nil {
			res.Colab = s.reauth.Status()
		} else {
			res.Colab = colab.ReauthStatus{Status: "ok", AuthMode: "oauth2"}
		}
		if res.Colab.Status != "awaiting_code" {
			if _, err := s.colabCLI.Usage(ctx); err == nil {
				if s.reauth != nil {
					s.reauth.MarkHealthy()
					res.Colab = s.reauth.Status()
				} else {
					s.window.ClearAuthExpired()
					res.Colab.Status = "ok"
					res.Colab.Message = ""
				}
			} else if errors.Is(err, colab.ErrAuthExpired) {
				s.handleColabAuthExpired(err)
				if s.reauth != nil {
					res.Colab = s.reauth.Status()
				} else {
					res.Colab = colab.ReauthStatus{Status: "expired", AuthMode: "oauth2", Message: err.Error()}
				}
			}
		}
	}

	if ad == nil || !ad.Configured() {
		res.AutoDL = AutoDLAuthView{Status: "unconfigured"}
	} else if bal, err := ad.GetWalletBalance(ctx); err != nil {
		res.AutoDL = AutoDLAuthView{Status: "invalid", Configured: true, Message: err.Error()}
	} else {
		res.AutoDL = AutoDLAuthView{Status: "ok", Configured: true, AvailableYuan: bal.AvailableYuan()}
	}

	s.mu.RLock()
	tailnet := s.cfg.Tailscale.Tailnet
	s.mu.RUnlock()
	if ts == nil || !ts.Configured() {
		res.Tailscale = TailscaleAuthView{Status: "unconfigured", Tailnet: tailnet}
	} else {
		res.Tailscale = TailscaleAuthView{Status: "ok", Configured: true, Tailnet: tailnet}
	}
	return res
}

// StartColabReauth initiates an interactive Google OAuth consent flow for expired/rotating colab-cli tokens.
func (s *Service) StartColabReauth(ctx context.Context, force bool) (colab.ReauthStatus, error) {
	if s.demoMode {
		return colab.ReauthStatus{
			Status:   "awaiting_code",
			AuthMode: "oauth2",
			AuthURL:  "https://accounts.google.com/o/oauth2/auth?client_id=demo-colab-cli&redirect_uri=https://sdk.cloud.google.com/applicationdefaultauthcode.html&response_type=code&demo=1",
			Message:  "Demo mode: paste any non-empty code (e.g. demo-ok) to simulate completion.",
		}, nil
	}
	if s.reauth == nil {
		return colab.ReauthStatus{Status: "unconfigured"}, fmt.Errorf("colab CLI re-auth manager not available")
	}
	st, err := s.reauth.Start(ctx, force)
	if err == nil && st.Status == "awaiting_code" {
		s.events.Publish("colab_reauth_started", "colab", "", "", "info", "Started Colab OAuth consent flow; awaiting authorization code", "")
	}
	return st, err
}

// CompleteColabReauth exchanges the user's Google authorization code and verifies `colab usage`.
func (s *Service) CompleteColabReauth(ctx context.Context, code string) (colab.UsageInfo, error) {
	if strings.TrimSpace(code) == "" {
		return colab.UsageInfo{}, fmt.Errorf("authorization code is required")
	}
	if s.demoMode {
		s.mu.Lock()
		s.demoOverviewColab.AuthStatus = "ok"
		s.demoOverviewColab.AuthMessage = ""
		u := colab.UsageInfo{
			BalanceCU:         s.demoOverviewColab.BalanceCU,
			RateCUPerHr:       s.demoOverviewColab.RateCUPerHr,
			ActiveAssignments: s.demoOverviewColab.ActiveAssignments,
		}
		s.mu.Unlock()
		s.events.Publish("colab_reauth_ok", "colab", "", "", "info", "Colab OAuth re-authenticated cleanly (demo)", "")
		return u, nil
	}
	if s.reauth == nil {
		return colab.UsageInfo{}, fmt.Errorf("colab CLI re-auth manager not available")
	}
	usage, err := s.reauth.Complete(ctx, code)
	if err != nil {
		return colab.UsageInfo{}, err
	}
	s.events.Publish("colab_reauth_ok", "colab", "", "", "info", fmt.Sprintf("Colab OAuth re-authenticated (balance %.2f CU)", usage.BalanceCU), "")
	return usage, nil
}

// UpdateCredentials hot-swaps AutoDL and/or Tailscale OAuth credentials in memory without restarting the daemon.
func (s *Service) UpdateCredentials(req UpdateCredentialsRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	var updated []string
	if tok := strings.TrimSpace(req.AutoDLToken); tok != "" {
		s.cfg.AutoDL.Token = config.SecretString(tok)
		if !s.demoMode {
			s.autodl = autodl.NewClient(tok, autodl.WithBaseURL(s.cfg.AutoDL.BaseURL))
		}
		updated = append(updated, "autodl_token")
	}

	cid := strings.TrimSpace(req.TailscaleClientID)
	csec := strings.TrimSpace(req.TailscaleClientSecret)
	tnet := strings.TrimSpace(req.TailscaleTailnet)
	if cid != "" || csec != "" || tnet != "" {
		if cid != "" {
			s.cfg.Tailscale.OAuthClientID = config.SecretString(cid)
		}
		if csec != "" {
			s.cfg.Tailscale.OAuthSecret = config.SecretString(csec)
		}
		if tnet != "" {
			s.cfg.Tailscale.Tailnet = tnet
		}
		if !s.demoMode {
			s.tailscale = tailscale.NewClient(
				s.cfg.Tailscale.Tailnet,
				s.cfg.Tailscale.OAuthClientID.Value(),
				s.cfg.Tailscale.OAuthSecret.Value(),
				tailscale.WithBaseURL(s.cfg.Tailscale.BaseURL),
			)
		}
		updated = append(updated, "tailscale_oauth")
	}
	if len(updated) == 0 {
		return fmt.Errorf("no credentials provided to update")
	}
	s.events.Publish("credentials_updated", "system", "", "", "info", "Updated runtime provider credentials in memory", strings.Join(updated, ", "))
	return nil
}

func (s *Service) mintTailscaleParams(ctx context.Context, base tailscale.BootstrapParams, join bool, name, provider string, tags []string) (tailscale.BootstrapParams, error) {
	params := base
	_, ts := s.providers()
	if join && ts != nil && ts.Configured() {
		mk, err := ts.MintAuthKey(ctx, tailscale.MintKeyRequest{
			Description:   fmt.Sprintf("gpufleet %s (%s)", name, provider),
			Tags:          tags,
			ExpirySeconds: s.cfg.Tailscale.AuthKeyExpirySec,
			Reusable:      false,
			Ephemeral:     true,
			Preauthorized: true,
		})
		if err != nil {
			return params, fmt.Errorf("mint tailscale auth key: %w", err)
		}
		params.AuthKey = mk.Key
	}
	return params, nil
}

func (s *Service) attachColabSessionNode(ctx context.Context, sess colab.SessionInfo, slotID, role string, joinTailscale bool, tags []string, baseTSParams tailscale.BootstrapParams) Node {
	if joinTailscale {
		tsParams, mintErr := s.mintTailscaleParams(ctx, baseTSParams, true, sess.Name, "colab", tags)
		if mintErr != nil {
			s.events.Publish("tailscale_warn", "colab", "colab:"+sess.Name, slotID, "warn", "Colab Tailscale key mint failed", mintErr.Error())
		} else {
			pyBoot := tailscale.RenderColabPythonBootstrap(tsParams, tsParams.AuthKey == "")
			if _, execErr := s.colabCLI.ExecCode(ctx, sess.Name, pyBoot, 180); execErr != nil {
				s.events.Publish("tailscale_warn", "colab", "colab:"+sess.Name, slotID, "warn", "Colab Tailscale userspace join failed", execErr.Error())
			} else {
				s.events.Publish("tailscale_ready", "colab", "colab:"+sess.Name, slotID, "info", "Colab joined tailnet via userspace-networking", baseTSParams.Hostname)
			}
		}
	}

	node := Node{
		ID:           "colab:" + sess.Name,
		Name:         sess.Name,
		Provider:     "colab",
		ProviderID:   sess.Endpoint,
		SlotID:       slotID,
		Role:         role,
		Status:       "running",
		GPUModel:     "Colab " + sess.Hardware,
		GPUCount:     1,
		VRAMGB:       estimateColabVRAM(sess.Hardware),
		Region:       "colab-managed",
		MachineShape: sess.MachineShape,
		Currency:     "CU",
		Keepalive:    KeepaliveNodeState{Enabled: true, State: "INIT"},
		Tailscale: TailscaleNodeState{
			Enabled:  joinTailscale,
			Hostname: baseTSParams.Hostname,
			Mode:     "userspace",
		},
		CreatedAt: utcISO(s.nowFn()),
	}
	s.mu.Lock()
	s.nodes[node.ID] = &node
	s.mu.Unlock()
	s.saveState()
	return node
}

// Provision provisions one compute node manually (or simulates creation in --demo mode) and optionally joins Tailscale.
func (s *Service) Provision(ctx context.Context, req ProvisionRequest) (ProvisionResponse, error) {
	if strings.TrimSpace(req.Name) == "" {
		req.Name = fmt.Sprintf("%s-%s-%d", strings.ToLower(req.Provider), strings.ToLower(req.Role), s.nowFn().Unix()%10000)
	}
	if req.Role == "" {
		req.Role = "worker"
	}
	if len(req.TailscaleTags) == 0 {
		req.TailscaleTags = append([]string(nil), s.cfg.Tailscale.DefaultTags...)
	}

	tsHostname := sanitizeHostname(fmt.Sprintf("%s-%s-%s", s.cfg.Tailscale.HostnamePrefix, req.Provider, req.Name))
	baseTSParams := tailscale.BootstrapParams{
		Hostname:        tsHostname,
		Provider:        req.Provider,
		Tags:            req.TailscaleTags,
		SOCKS5Port:      s.cfg.Tailscale.SOCKS5Port,
		HTTPProxyPort:   s.cfg.Tailscale.HTTPProxyPort,
		PreferUserspace: s.cfg.Tailscale.PreferUserspace,
	}
	previewShell := tailscale.RenderBootstrapScript(baseTSParams, true)

	if s.demoMode {
		return s.provisionDemo(req, tsHostname, previewShell)
	}

	ad, _ := s.providers()

	switch strings.ToLower(req.Provider) {
	case "autodl":
		if ad == nil || !ad.Configured() {
			return ProvisionResponse{}, fmt.Errorf("autodl developer token not configured")
		}
		bal, err := ad.GetWalletBalance(ctx)
		if err == nil && bal.AvailableYuan() < s.cfg.AutoDL.MinBalanceYuan {
			return ProvisionResponse{}, fmt.Errorf("autodl balance %.2f CNY below min floor %.2f CNY", bal.AvailableYuan(), s.cfg.AutoDL.MinBalanceYuan)
		}
		specUUID := req.GPUSpec
		if hint := autodl.SpecUUIDHint(req.GPUSpec); hint != "" && !strings.Contains(req.GPUSpec, "-") && req.GPUSpec != "h800" && req.GPUSpec != "4090D" {
			specUUID = hint
		}
		if specUUID == "" {
			specUUID = "v-48g"
		}
		img := req.ImageUUID
		if img == "" {
			img = s.cfg.AutoDL.DefaultImage
		}
		var dcs []string
		if req.Region != "" {
			dcs = []string{req.Region}
		} else {
			dcs = s.cfg.AutoDL.DefaultRegions
		}
		startCmd := req.BootstrapCmd
		if req.JoinTailscale {
			tsParams, err := s.mintTailscaleParams(ctx, baseTSParams, true, req.Name, req.Provider, req.TailscaleTags)
			if err != nil {
				return ProvisionResponse{}, err
			}
			bootstrapShell := tailscale.RenderBootstrapScript(tsParams, tsParams.AuthKey == "")
			if startCmd != "" {
				startCmd = bootstrapShell + "\n" + startCmd
			} else {
				startCmd = bootstrapShell
			}
		}
		uuid, err := ad.CreateInstancePro(ctx, autodl.CreateInstanceProRequest{
			DataCenterList:       dcs,
			ReqGPUAmount:         1,
			ExpandSystemDiskByGB: 0,
			GPUSpecUUID:          specUUID,
			ImageUUID:            img,
			CUDAVersionFrom:      118,
			InstanceName:         req.Name,
			StartCommand:         startCmd,
		})
		if err != nil {
			s.events.Publish("provision_failed", "autodl", "", req.AssignToSlotID, "error", "AutoDL create failed", err.Error())
			return ProvisionResponse{}, err
		}

		node := Node{
			ID:           "autodl:" + uuid,
			Name:         req.Name,
			Provider:     "autodl",
			ProviderID:   uuid,
			SlotID:       req.AssignToSlotID,
			Role:         req.Role,
			Status:       autodl.StatusStarting,
			GPUModel:     req.GPUSpec,
			GPUCount:     1,
			VRAMGB:       autodl.VRAMHintGB(specUUID),
			Region:       strings.Join(dcs, ","),
			MachineShape: specUUID,
			Currency:     "CNY",
			Tailscale: TailscaleNodeState{
				Enabled:  req.JoinTailscale,
				Hostname: tsHostname,
				Mode:     "userspace",
			},
			CreatedAt: utcISO(s.nowFn()),
		}
		if snap, snapErr := ad.GetInstanceProSnapshot(ctx, uuid); snapErr == nil {
			node.Status = autodl.StatusRunning
			node.SSHCommand = snap.SSHCommand
			node.Region = snap.RegionSign
			if snap.SnapshotGPUAliasName != "" {
				node.GPUModel = snap.SnapshotGPUAliasName
			}
			node.CostPerHour = snap.PaygYuanPerHour()
			if snap.JupyterDomain != "" {
				node.JupyterURL = "https://" + snap.JupyterDomain
			}
		}
		s.mu.Lock()
		s.nodes[node.ID] = &node
		s.mu.Unlock()
		s.saveState()
		s.events.Publish("provision_ok", "autodl", node.ID, req.AssignToSlotID, "info", fmt.Sprintf("Created AutoDL Pro instance %s (%s)", uuid, node.MachineShape), "")
		return ProvisionResponse{OK: true, Node: node, BootstrapScript: previewShell}, nil

	case "colab":
		if s.colabCLI == nil {
			return ProvisionResponse{}, fmt.Errorf("colab CLI runner not configured")
		}
		t0 := s.nowFn()
		sess, err := s.colabCLI.CreateSession(ctx, colab.CreateSessionRequest{
			SessionName: req.Name,
			GPU:         req.GPUSpec,
			HighMem:     req.HighMem,
		})
		elapsed := s.nowFn().Sub(t0).Milliseconds()
		rec := colab.ProbeRecord{GPU: strings.ToUpper(req.GPUSpec), HighMem: req.HighMem, LastProbeAt: s.nowFn(), ElapsedMS: elapsed}
		if err != nil {
			rec.LastOutcome = err.Error()
			s.window.RecordProbe(rec)
			switch {
			case errors.Is(err, colab.ErrAuthExpired):
				s.handleColabAuthExpired(err)
			case errors.Is(err, colab.ErrCircuitBreaker):
				s.window.TripBreaker(err.Error())
				s.events.Publish("circuit_breaker", "colab", "", req.AssignToSlotID, "error", "Colab tripped anti-risk circuit breaker", err.Error())
			case errors.Is(err, colab.ErrMCPConfig):
				s.events.Publish("probe_config_error", "colab", "", req.AssignToSlotID, "error", "Colab MCP quota project or IAM misconfigured", err.Error())
			default:
				s.events.Publish("probe_unavailable", "colab", "", req.AssignToSlotID, "warn", "Colab returned pool unavailable", err.Error())
			}
			return ProvisionResponse{}, err
		}
		rec.LastOutcome = "Session READY"
		s.window.RecordProbe(rec)

		node := s.attachColabSessionNode(ctx, sess, req.AssignToSlotID, req.Role, req.JoinTailscale, req.TailscaleTags, baseTSParams)
		s.events.Publish("provision_ok", "colab", node.ID, req.AssignToSlotID, "info", fmt.Sprintf("Acquired Colab session %s (%s)", sess.Name, sess.Hardware), "")
		return ProvisionResponse{OK: true, Node: node, BootstrapScript: previewShell}, nil

	default:
		return ProvisionResponse{}, fmt.Errorf("unsupported provider %q", req.Provider)
	}
}

func (s *Service) provisionDemo(req ProvisionRequest, tsHostname, previewShell string) (ProvisionResponse, error) {
	s.mu.Lock()
	s.nextDemoSeq++
	seq := s.nextDemoSeq
	now := s.nowFn()
	var id, provID, gpuModel, region, shape, currency string
	var vram int
	var cost float64
	if strings.ToLower(req.Provider) == "colab" {
		id = "colab:" + req.Name
		provID = fmt.Sprintf("gpu-demo-ep-%d", seq)
		gpuModel = "Colab " + strings.ToUpper(req.GPUSpec)
		region = "colab-managed"
		shape = "Standard"
		if req.HighMem {
			shape = "High-RAM"
		}
		currency = "CU"
		vram = estimateColabVRAM(req.GPUSpec)
		cost = 2.73
	} else {
		provID = fmt.Sprintf("pro-demo%d", seq)
		id = "autodl:" + provID
		gpuModel = req.GPUSpec
		if gpuModel == "" {
			gpuModel = "RTX 4090"
		}
		region = req.Region
		if region == "" {
			region = "westDC2"
		}
		shape = autodl.SpecUUIDHint(gpuModel)
		if shape == "" {
			shape = gpuModel
		}
		currency = "CNY"
		vram = autodl.VRAMHintGB(shape)
		cost = 2.68
	}
	node := Node{
		ID:           id,
		Name:         req.Name,
		Provider:     strings.ToLower(req.Provider),
		ProviderID:   provID,
		SlotID:       req.AssignToSlotID,
		Role:         req.Role,
		Status:       "running",
		GPUModel:     gpuModel,
		GPUCount:     1,
		VRAMGB:       vram,
		Region:       region,
		MachineShape: shape,
		CostPerHour:  cost,
		Currency:     currency,
		Keepalive:    KeepaliveNodeState{Enabled: strings.ToLower(req.Provider) == "colab", State: "OK"},
		Tailscale: TailscaleNodeState{
			Enabled:    req.JoinTailscale,
			IP:         fmt.Sprintf("100.80.15.%d", 30+int(seq%200)),
			Hostname:   tsHostname,
			DeviceID:   fmt.Sprintf("demo-dev-%d", seq),
			Online:     req.JoinTailscale,
			Mode:       "userspace",
			Relay:      "direct",
			LastSeenAt: utcISO(now),
		},
		CreatedAt: utcISO(now),
	}
	s.nodes[id] = &node
	s.mu.Unlock()
	s.events.Publish("provision_ok", node.Provider, node.ID, req.AssignToSlotID, "info", fmt.Sprintf("Provisioned %s (%s)", node.Name, node.GPUModel), "")
	return ProvisionResponse{OK: true, Node: node, BootstrapScript: previewShell}, nil
}

// NodeAction executes power_on, power_off, safe_release, ping_keepalive, or rejoin_tailscale.
func (s *Service) NodeAction(ctx context.Context, nodeID string, action string) (ActionResponse, error) {
	s.mu.RLock()
	nodePtr, exists := s.nodes[nodeID]
	var nodeCopy Node
	if exists && nodePtr != nil {
		nodeCopy = *nodePtr
	}
	s.mu.RUnlock()
	if !exists {
		return ActionResponse{}, fmt.Errorf("node %q not found", nodeID)
	}

	if s.demoMode {
		return s.nodeActionDemo(nodeID, nodeCopy, action)
	}

	ad, ts := s.providers()

	switch action {
	case "ping_keepalive":
		if nodeCopy.Provider != "colab" || s.keepalive == nil {
			return ActionResponse{}, fmt.Errorf("ping_keepalive applies only to active Colab sessions")
		}
		st := s.keepalive.Tick(ctx, nodeCopy.Name, true)
		s.mu.Lock()
		if n := s.nodes[nodeID]; n != nil {
			n.Keepalive.State = st.State
			n.Keepalive.LSOKCount = st.LSOKCount
			n.Keepalive.ExecOKCount = st.ExecOKCount
			n.Keepalive.LastLSAt = utcISO(st.LastLSAt)
			n.Keepalive.LastExecAt = utcISO(st.LastExecAt)
			n.Keepalive.LastError = st.LastError
			nodeCopy = *n
		}
		s.mu.Unlock()
		s.events.Publish("keepalive_ping", "colab", nodeID, nodeCopy.SlotID, "info", "Keepalive probe executed", "state="+st.State)
		return ActionResponse{OK: true, Action: action, Node: &nodeCopy, Steps: []string{"colab ls ok", "colab exec ok"}}, nil

	case "power_off":
		if nodeCopy.Provider != "autodl" || ad == nil {
			return ActionResponse{}, fmt.Errorf("power_off supported on AutoDL instances")
		}
		if err := ad.PowerOffInstancePro(ctx, nodeCopy.ProviderID); err != nil {
			return ActionResponse{}, err
		}
		s.mu.Lock()
		if n := s.nodes[nodeID]; n != nil {
			n.Status = autodl.StatusShuttingDown
			n.LifecycleStep = "shutting_down"
			nodeCopy = *n
		}
		s.mu.Unlock()
		s.events.Publish("power_off", "autodl", nodeID, nodeCopy.SlotID, "info", "Sent AutoDL power_off", nodeCopy.ProviderID)
		return ActionResponse{OK: true, Action: action, Node: &nodeCopy, Steps: []string{"power_off requested"}}, nil

	case "power_on":
		if nodeCopy.Provider != "autodl" || ad == nil {
			return ActionResponse{}, fmt.Errorf("power_on supported on AutoDL instances")
		}
		if _, err := ad.PowerOnInstancePro(ctx, nodeCopy.ProviderID, ""); err != nil {
			return ActionResponse{}, err
		}
		s.mu.Lock()
		if n := s.nodes[nodeID]; n != nil {
			n.Status = autodl.StatusStarting
			n.LifecycleStep = "starting"
			nodeCopy = *n
		}
		s.mu.Unlock()
		s.events.Publish("power_on", "autodl", nodeID, nodeCopy.SlotID, "info", "Sent AutoDL power_on (payload=gpu)", nodeCopy.ProviderID)
		return ActionResponse{OK: true, Action: action, Node: &nodeCopy, Steps: []string{"power_on requested"}}, nil

	case "safe_release":
		steps := make([]string, 0)
		if nodeCopy.Provider == "autodl" {
			if ad == nil {
				return ActionResponse{}, fmt.Errorf("autodl client unavailable")
			}
			var err error
			poll := time.Duration(max(1, s.cfg.AutoDL.PollIntervalSec)) * time.Second
			steps, err = ad.SafeReleaseInstancePro(ctx, nodeCopy.ProviderID, poll, func(step string) {
				s.mu.Lock()
				if n := s.nodes[nodeID]; n != nil {
					n.LifecycleStep = step
					if step == "shutting_down" || step == "shutdown" {
						n.Status = step
					}
				}
				s.mu.Unlock()
				s.events.Publish("safe_release_step", "autodl", nodeID, nodeCopy.SlotID, "info", "Safe release step: "+step, "")
			})
			if err != nil {
				return ActionResponse{Steps: steps}, err
			}
		} else if nodeCopy.Provider == "colab" {
			if s.colabCLI == nil {
				return ActionResponse{}, fmt.Errorf("colab CLI unavailable")
			}
			if err := s.colabCLI.StopSession(ctx, nodeCopy.Name); err != nil {
				return ActionResponse{}, err
			}
			if s.keepalive != nil {
				s.keepalive.Forget(nodeCopy.Name)
			}
			steps = append(steps, "colab stop ok")
		}
		if nodeCopy.Tailscale.DeviceID != "" && ts != nil && ts.Configured() {
			if err := ts.DeleteDevice(ctx, nodeCopy.Tailscale.DeviceID); err == nil {
				steps = append(steps, "tailscale device removed")
			} else {
				steps = append(steps, "tailscale delete skipped: "+err.Error())
			}
		}
		s.mu.Lock()
		delete(s.nodes, nodeID)
		s.detachNodeFromSlotsLocked(nodeID)
		s.mu.Unlock()
		s.saveState()
		s.events.Publish("safe_release_done", nodeCopy.Provider, nodeID, nodeCopy.SlotID, "info", "Released node cleanly", strings.Join(steps, " -> "))
		return ActionResponse{OK: true, Action: action, Steps: steps}, nil

	case "rejoin_tailscale":
		if nodeCopy.Provider != "colab" || s.colabCLI == nil || ts == nil || !ts.Configured() {
			return ActionResponse{}, fmt.Errorf("rejoin_tailscale requires configured Colab CLI and Tailscale OAuth")
		}
		mk, err := ts.MintAuthKey(ctx, tailscale.MintKeyRequest{
			Description:   "gpufleet rejoin " + nodeCopy.Name,
			Tags:          s.cfg.Tailscale.DefaultTags,
			ExpirySeconds: s.cfg.Tailscale.AuthKeyExpirySec,
			Ephemeral:     true,
			Preauthorized: true,
		})
		if err != nil {
			return ActionResponse{}, err
		}
		py := tailscale.RenderColabPythonBootstrap(tailscale.BootstrapParams{
			Hostname:        nodeCopy.Tailscale.Hostname,
			Provider:        nodeCopy.Provider,
			AuthKey:         mk.Key,
			Tags:            s.cfg.Tailscale.DefaultTags,
			SOCKS5Port:      s.cfg.Tailscale.SOCKS5Port,
			HTTPProxyPort:   s.cfg.Tailscale.HTTPProxyPort,
			PreferUserspace: true,
		}, false)
		if _, err := s.colabCLI.ExecCode(ctx, nodeCopy.Name, py, 180); err != nil {
			return ActionResponse{}, err
		}
		s.events.Publish("tailscale_ready", "colab", nodeID, nodeCopy.SlotID, "info", "Rejoined tailnet via userspace-networking", nodeCopy.Tailscale.Hostname)
		return ActionResponse{OK: true, Action: action, Node: &nodeCopy, Steps: []string{"minted ephemeral key", "executed userspace bootstrap"}}, nil

	default:
		return ActionResponse{}, fmt.Errorf("unknown action %q", action)
	}
}

func (s *Service) nodeActionDemo(nodeID string, n Node, action string) (ActionResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.nodes[nodeID]
	if cur == nil {
		return ActionResponse{}, fmt.Errorf("node %q not found", nodeID)
	}
	now := utcISO(s.nowFn())
	switch action {
	case "ping_keepalive":
		cur.Keepalive.LastLSAt = now
		cur.Keepalive.LastExecAt = now
		cur.Keepalive.LSOKCount++
		cur.Keepalive.ExecOKCount++
		cur.Keepalive.State = "OK"
		cp := *cur
		s.events.Publish("keepalive_ping", cur.Provider, nodeID, cur.SlotID, "info", "Demo keepalive heartbeat OK", "")
		return ActionResponse{OK: true, Action: action, Node: &cp, Steps: []string{"colab ls ok", "colab exec ok"}}, nil
	case "power_off":
		cur.Status = "shutdown"
		cur.LifecycleStep = "shutdown"
		cp := *cur
		s.events.Publish("power_off", cur.Provider, nodeID, cur.SlotID, "info", "Demo instance powered off", "")
		return ActionResponse{OK: true, Action: action, Node: &cp, Steps: []string{"power_off", "shutting_down", "shutdown"}}, nil
	case "power_on":
		cur.Status = "running"
		cur.LifecycleStep = ""
		cp := *cur
		s.events.Publish("power_on", cur.Provider, nodeID, cur.SlotID, "info", "Demo instance powered on", "")
		return ActionResponse{OK: true, Action: action, Node: &cp, Steps: []string{"power_on", "running"}}, nil
	case "safe_release":
		delete(s.nodes, nodeID)
		s.detachNodeFromSlotsLocked(nodeID)
		steps := []string{"power_off", "shutting_down", "shutdown", "released", "tailscale device removed"}
		s.events.Publish("safe_release_done", n.Provider, nodeID, n.SlotID, "info", "Released node cleanly (demo)", strings.Join(steps, " -> "))
		return ActionResponse{OK: true, Action: action, Steps: steps}, nil
	case "rejoin_tailscale":
		cur.Tailscale.Online = true
		cur.Tailscale.LastSeenAt = now
		cp := *cur
		s.events.Publish("tailscale_ready", cur.Provider, nodeID, cur.SlotID, "info", "Rejoined tailnet via userspace-networking (demo)", "")
		return ActionResponse{OK: true, Action: action, Node: &cp, Steps: []string{"tailscaled userspace up"}}, nil
	default:
		return ActionResponse{}, fmt.Errorf("unknown action %q", action)
	}
}

func (s *Service) detachNodeFromSlotsLocked(nodeID string) {
	for i := range s.slots {
		filtered := make([]string, 0, len(s.slots[i].AssignedNodeIDs))
		for _, id := range s.slots[i].AssignedNodeIDs {
			if id != nodeID {
				filtered = append(filtered, id)
			}
		}
		s.slots[i].AssignedNodeIDs = filtered
		if len(filtered) < s.slots[i].TargetCount {
			s.slots[i].State = "hunting"
		}
	}
}

func (s *Service) adoptSlotOrphan(ctx context.Context, sl SlotSpec, allowedGPUs []string) (*Node, error) {
	if s.colabCLI == nil || len(allowedGPUs) == 0 {
		return nil, nil
	}
	sessName := sl.ID + "-colab"
	sess, err := s.colabCLI.AdoptOrphanSession(ctx, sessName, allowedGPUs)
	if err != nil {
		if errors.Is(err, colab.ErrAuthExpired) {
			s.handleColabAuthExpired(err)
		}
		return nil, err
	}
	if sess == nil {
		return nil, nil
	}
	tsHostname := sanitizeHostname(fmt.Sprintf("%s-colab-%s", s.cfg.Tailscale.HostnamePrefix, sess.Name))
	baseTSParams := tailscale.BootstrapParams{
		Hostname:        tsHostname,
		Provider:        "colab",
		Tags:            append([]string(nil), s.cfg.Tailscale.DefaultTags...),
		SOCKS5Port:      s.cfg.Tailscale.SOCKS5Port,
		HTTPProxyPort:   s.cfg.Tailscale.HTTPProxyPort,
		PreferUserspace: s.cfg.Tailscale.PreferUserspace,
	}
	node := s.attachColabSessionNode(ctx, *sess, sl.ID, sl.Role, sl.JoinTailscale, baseTSParams.Tags, baseTSParams)
	s.events.Publish("orphan_adopted", "colab", node.ID, sl.ID, "info", fmt.Sprintf("Adopted orphan Colab runtime %s (%s) into %s", sess.Endpoint, sess.Hardware, sess.Name), "")
	return &node, nil
}

// Reconcile evaluates slots by priority DESC, reserves Colab concurrency slots for reserved learners,
// adopts orphan Colab allocations before new probes, short-circuits 503-exhausted pools within a window,
// and falls back across the ordered waterfall cleanly.
func (s *Service) Reconcile(ctx context.Context) ReconcileResult {
	now := s.nowFn()
	nowStr := utcISO(now)
	if !s.demoMode {
		_ = s.syncLiveNodes(ctx)
	}

	actions := make([]string, 0)
	s.mu.Lock()
	slots := cloneSliceNonNil(s.slots)
	s.mu.Unlock()

	sort.SliceStable(slots, func(i, j int) bool {
		return slots[i].Priority > slots[j].Priority
	})

	if !s.demoMode && s.keepalive != nil {
		s.mu.RLock()
		var colabNames []string
		for _, n := range s.nodes {
			if n != nil && n.Provider == "colab" && n.Keepalive.Enabled && !strings.HasPrefix(n.ID, "colab:orphan:") {
				colabNames = append(colabNames, n.Name)
			}
		}
		s.mu.RUnlock()
		for _, name := range colabNames {
			st := s.keepalive.Tick(ctx, name, false)
			if st.State == "LOST" {
				actions = append(actions, "keepalive_lost:"+name)
				s.events.Publish("keepalive_lost", "colab", "colab:"+name, "", "warn", "Colab session lost on server after 2 checks", st.LastError)
			}
		}
	}

	var colabUsage colab.UsageInfo
	var hasColabUsage bool
	windowAllowed := s.demoMode || s.window.AllowWindow(now)

	if !s.demoMode && s.colabCLI != nil {
		if u, err := s.colabCLI.Usage(ctx); err == nil {
			colabUsage = u
			hasColabUsage = true
			if s.reauth != nil {
				s.reauth.MarkHealthy()
			} else {
				s.window.ClearAuthExpired()
			}
		} else if errors.Is(err, colab.ErrAuthExpired) {
			s.handleColabAuthExpired(err)
			windowAllowed = false
		}
	}

	// Pre-prune assigned node IDs and count unsatisfied slots that reserve Colab concurrency quota.
	reservedUnsatisfied := 0
	for idx, sl := range slots {
		s.mu.RLock()
		validIDs := make([]string, 0)
		seen := make(map[string]bool)
		for _, nid := range sl.AssignedNodeIDs {
			if n := s.nodes[nid]; n != nil && (n.Status == "running" || n.Status == "starting") {
				validIDs = append(validIDs, nid)
				seen[nid] = true
			}
		}
		for nid, n := range s.nodes {
			if n != nil && n.SlotID == sl.ID && !seen[nid] && (n.Status == "running" || n.Status == "starting") {
				validIDs = append(validIDs, nid)
				seen[nid] = true
			}
		}
		s.mu.RUnlock()

		sl.Candidates = nonNilSlice(sl.Candidates)
		sl.AssignedNodeIDs = validIDs
		if len(validIDs) >= max(1, sl.TargetCount) {
			sl.State = "satisfied"
			sl.LastError = ""
		} else if sl.ReserveColabQuota {
			reservedUnsatisfied++
		}
		slots[idx] = sl
	}

	activeColab := 0
	if hasColabUsage {
		activeColab = colabUsage.ActiveAssignments
	} else {
		s.mu.RLock()
		for _, n := range s.nodes {
			if n != nil && n.Provider == "colab" && (n.Status == "running" || n.Status == "starting") {
				activeColab++
			}
		}
		s.mu.RUnlock()
	}

	ad, _ := s.providers()
	var probedColabThisPass bool

	for idx, sl := range slots {
		if sl.State == "satisfied" {
			continue
		}

		sl.LastAttemptAt = nowStr
		if s.demoMode {
			sl.State = "hunting"
			sl.LastError = "demo mode: Colab pools cooling down until next 15m window"
			slots[idx] = sl
			actions = append(actions, "demo_checked:"+sl.ID)
			continue
		}

		var slotColabGPUs []string
		for _, c := range sl.Candidates {
			if strings.ToLower(c.Provider) == "colab" && strings.TrimSpace(c.GPU) != "" {
				slotColabGPUs = append(slotColabGPUs, strings.ToUpper(strings.TrimSpace(c.GPU)))
			}
		}

		var triedOrphan bool
		var provisioned bool
		var lastErr string
		for _, cand := range sl.Candidates {
			switch strings.ToLower(cand.Provider) {
			case "colab":
				if s.colabCLI == nil {
					continue
				}
				if !triedOrphan {
					triedOrphan = true
					if adopted, adoptErr := s.adoptSlotOrphan(ctx, sl, slotColabGPUs); adoptErr == nil && adopted != nil {
						sl.AssignedNodeIDs = append(sl.AssignedNodeIDs, adopted.ID)
						sl.State = "satisfied"
						sl.LastError = ""
						actions = append(actions, "adopted:"+adopted.ID)
						if sl.ReserveColabQuota && reservedUnsatisfied > 0 {
							reservedUnsatisfied--
						}
						if activeColab == 0 {
							activeColab = 1
						}
						provisioned = true
					} else if errors.Is(adoptErr, colab.ErrAuthExpired) {
						windowAllowed = false
						lastErr = adoptErr.Error()
					}
					if provisioned {
						break
					}
				}

				otherReserved := reservedUnsatisfied
				if sl.ReserveColabQuota && otherReserved > 0 {
					otherReserved--
				}
				allowedActive := max(1, s.cfg.Colab.MaxActiveSessions) - otherReserved
				if activeColab >= allowedActive {
					lastErr = fmt.Sprintf("Colab concurrency slot reserved for higher-priority slots (active=%d allowed=%d)", activeColab, allowedActive)
					continue
				}
				if !windowAllowed {
					if exp, reason := s.window.AuthStatus(); exp && reason != "" {
						lastErr = reason
					}
					continue
				}
				if s.window.IsExhaustedInWindow(cand.GPU, cand.HighMem) {
					lastErr = fmt.Sprintf("Colab %s pool already 503-exhausted in current 15m window", strings.ToUpper(cand.GPU))
					continue
				}
				if hasColabUsage && colabUsage.BalanceCU < s.cfg.Colab.MinBalanceCU {
					lastErr = fmt.Sprintf("Colab CU %.2f below floor %.2f", colabUsage.BalanceCU, s.cfg.Colab.MinBalanceCU)
					continue
				}
				probedColabThisPass = true
				sessName := sl.ID + "-colab"
				tProbe := s.nowFn()
				resp, err := s.Provision(ctx, ProvisionRequest{
					Provider:       "colab",
					Name:           sessName,
					Role:           sl.Role,
					GPUSpec:        cand.GPU,
					HighMem:        cand.HighMem,
					JoinTailscale:  sl.JoinTailscale,
					AssignToSlotID: sl.ID,
				})
				elapsedProbe := s.nowFn().Sub(tProbe)
				if err == nil {
					sl.AssignedNodeIDs = append(sl.AssignedNodeIDs, resp.Node.ID)
					sl.State = "satisfied"
					sl.LastError = ""
					actions = append(actions, "provisioned:"+resp.Node.ID)
					activeColab++
					if sl.ReserveColabQuota && reservedUnsatisfied > 0 {
						reservedUnsatisfied--
					}
					provisioned = true
				} else {
					lastErr = err.Error()
					switch {
					case errors.Is(err, colab.ErrAuthExpired):
						windowAllowed = false
					case errors.Is(err, colab.ErrCircuitBreaker):
						windowAllowed = false
					case errors.Is(err, colab.ErrPoolUnavailable):
						s.window.MarkExhausted(cand.GPU, cand.HighMem)
						if elapsedProbe >= 20*time.Second && s.cfg.Colab.Post503ReconcileSec > 0 {
							_ = s.post503WaitFn(ctx, time.Duration(s.cfg.Colab.Post503ReconcileSec)*time.Second)
							if ghost, _ := s.adoptSlotOrphan(ctx, sl, slotColabGPUs); ghost != nil {
								sl.AssignedNodeIDs = append(sl.AssignedNodeIDs, ghost.ID)
								sl.State = "satisfied"
								sl.LastError = ""
								actions = append(actions, "adopted_post_503:"+ghost.ID)
								activeColab++
								if sl.ReserveColabQuota && reservedUnsatisfied > 0 {
									reservedUnsatisfied--
								}
								provisioned = true
							}
						}
					}
				}
			case "autodl":
				if ad == nil || !ad.Configured() {
					continue
				}
				if err := s.checkAutoDLStockAndPrice(ctx, ad, cand); err != nil {
					lastErr = err.Error()
					continue
				}
				instName := sl.ID + "-autodl"
				resp, err := s.Provision(ctx, ProvisionRequest{
					Provider:       "autodl",
					Name:           instName,
					Role:           sl.Role,
					GPUSpec:        cand.GPU,
					Region:         cand.Region,
					ImageUUID:      cand.ImageUUID,
					MaxPriceYuanHr: cand.MaxPriceYuan,
					JoinTailscale:  sl.JoinTailscale,
					AssignToSlotID: sl.ID,
				})
				if err == nil {
					sl.AssignedNodeIDs = append(sl.AssignedNodeIDs, resp.Node.ID)
					sl.State = "satisfied"
					sl.LastError = ""
					actions = append(actions, "provisioned:"+resp.Node.ID)
					if sl.ReserveColabQuota && reservedUnsatisfied > 0 {
						reservedUnsatisfied--
					}
					provisioned = true
				} else {
					lastErr = err.Error()
				}
			}
			if provisioned {
				break
			}
		}
		if !provisioned {
			sl.State = "hunting"
			if lastErr != "" {
				sl.LastError = lastErr
			}
		}
		slots[idx] = sl
	}

	if probedColabThisPass {
		s.window.AdvanceWindow(now, 24.0)
	}

	s.mu.Lock()
	s.slots = slots
	s.mu.Unlock()
	s.saveState()

	return ReconcileResult{
		OK:           true,
		ReconciledAt: nowStr,
		Actions:      actions,
	}
}

func (s *Service) checkAutoDLStockAndPrice(ctx context.Context, ad AutoDLBackend, cand CandidateSpec) error {
	regions := s.cfg.AutoDL.DefaultRegions
	if cand.Region != "" {
		regions = []string{cand.Region}
	}
	var priceMaxMilli int
	if cand.MaxPriceYuan > 0 {
		priceMaxMilli = int(cand.MaxPriceYuan * 1000)
	}
	items, err := ad.ScanRegionsStock(ctx, regions, autodl.RegionGPUStockRequest{
		PriceMaxMilli: priceMaxMilli,
	})
	if err != nil {
		return err
	}
	wantSpec := strings.ToLower(strings.TrimSpace(cand.GPU))
	for _, it := range items {
		if it.IdleGPUs <= 0 {
			continue
		}
		if strings.ToLower(it.SpecUUIDHint) == wantSpec || strings.ToLower(it.GPUModel) == wantSpec {
			return nil
		}
	}
	return fmt.Errorf("%w: no idle %s in %v within price filter", autodl.ErrOutOfStock, cand.GPU, regions)
}

func estimateColabVRAM(hardware string) int {
	switch strings.ToUpper(strings.TrimSpace(hardware)) {
	case "H100":
		return 80
	case "A100":
		return 40
	case "G4":
		return 48
	case "L4":
		return 22
	case "T4":
		return 15
	default:
		return 16
	}
}

func sanitizeHostname(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(raw) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-':
			b.WriteRune(r)
		case r == '_' || r == ' ' || r == ':':
			b.WriteByte('-')
		}
	}
	res := strings.Trim(b.String(), "-")
	if len(res) > 48 {
		res = res[:48]
	}
	if res == "" {
		return "gpufleet-node"
	}
	return res
}
