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

	"github.com/zhiyue/gpufleet/internal/autodl"
	"github.com/zhiyue/gpufleet/internal/colab"
	"github.com/zhiyue/gpufleet/internal/config"
	"github.com/zhiyue/gpufleet/internal/tailscale"
)

// ColabBackend defines the subset of official `colab` CLI calls used by the coordinator.
type ColabBackend interface {
	Usage(ctx context.Context) (colab.UsageInfo, error)
	Sessions(ctx context.Context) ([]colab.SessionInfo, error)
	CreateSession(ctx context.Context, req colab.CreateSessionRequest) (colab.SessionInfo, error)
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
	cfg       config.Config
	demoMode  bool
	colabCLI  ColabBackend
	keepalive *colab.KeepaliveSupervisor
	window    *colab.WindowScheduler
	autodl    AutoDLBackend
	tailscale TailscaleBackend
	events    *EventBus
	nowFn     func() time.Time
	startedAt time.Time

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
	Config    config.Config
	DemoMode  bool
	Colab     ColabBackend
	AutoDL    AutoDLBackend
	Tailscale TailscaleBackend
	NowFunc   func() time.Time
}

// NewService constructs a Service, loads persisted state, or initializes interactive demo state if DemoMode is enabled.
func NewService(deps ServiceDeps) *Service {
	nowFn := deps.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	s := &Service{
		cfg:       deps.Config,
		demoMode:  deps.DemoMode,
		colabCLI:  deps.Colab,
		window:    colab.NewWindowScheduler(deps.Config.Colab.PacingGridSec),
		autodl:    deps.AutoDL,
		tailscale: deps.Tailscale,
		events:    NewEventBus(500),
		nowFn:     nowFn,
		startedAt: nowFn(),
		nodes:     make(map[string]*Node),
	}
	if s.colabCLI != nil {
		s.keepalive = colab.NewKeepaliveSupervisor(s.colabCLI, colab.KeepaliveConfig{
			LSInterval:        time.Duration(deps.Config.Colab.KeepaliveLSInterval) * time.Second,
			ExecInterval:      time.Duration(deps.Config.Colab.KeepaliveExecInterval) * time.Second,
			LostConfirmations: deps.Config.Colab.LostConfirmations,
		})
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
			ID:               sl.ID,
			Role:             sl.Role,
			TargetCount:      max(1, sl.TargetCount),
			Candidates:       cands,
			JoinTailscale:    sl.JoinTailscale,
			KeepaliveEnabled: sl.KeepaliveEnabled,
			AssignedNodeIDs:  []string{},
			State:            "hunting",
		})
	}

	if deps.DemoMode {
		seedDemoData(s)
	} else {
		_ = s.loadState()
	}
	return s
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
		Slots: append([]SlotSpec(nil), s.slots...),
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
		winIdx, nextWin, tripped, tripReason, _ := s.window.Status()
		nextWinStr := ""
		if !nextWin.IsZero() {
			nextWinStr = utcISO(nextWin)
		}
		ov.Colab = ColabOverview{
			Channel:               "colab-cli",
			Configured:            s.colabCLI != nil,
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
			}
		}

		ov.AutoDL = AutoDLOverview{
			Channel:    "openapi",
			Configured: s.autodl != nil && s.autodl.Configured(),
		}
		if ov.AutoDL.Configured {
			if bal, err := s.autodl.GetWalletBalance(ctx); err == nil {
				ov.AutoDL.AvailableYuan = bal.AvailableYuan()
				ov.AutoDL.AssetsMilliYuan = bal.Assets
				ov.AutoDL.BlockedMilliYuan = bal.BlockedAsset
				ov.AutoDL.VoucherYuan = bal.VoucherYuan()
			}
		}

		ov.Tailscale = TailOverview{
			Channel:    "oauth-v2+userspace",
			Configured: s.tailscale != nil && s.tailscale.Configured(),
			Tailnet:    s.cfg.Tailscale.Tailnet,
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

func (s *Service) syncLiveNodes(ctx context.Context) error {
	var tsByHostname map[string]tailscale.Device
	if s.tailscale != nil && s.tailscale.Configured() {
		if devs, err := s.tailscale.ListDevices(ctx); err == nil {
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

	if s.autodl != nil && s.autodl.Configured() {
		if instances, err := s.autodl.ListAllInstancesPro(ctx); err == nil {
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
		stock := append([]StockEntry(nil), s.demoStock...)
		probes := append([]ColabProbeEntry(nil), s.demoProbes...)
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

	var outAutoDL []StockEntry
	if s.autodl != nil && s.autodl.Configured() {
		if len(regions) == 0 {
			regions = s.cfg.AutoDL.DefaultRegions
		}
		items, err := s.autodl.ScanRegionsStock(ctx, regions, autodl.RegionGPUStockRequest{})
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
		if sl.AssignedNodeIDs == nil {
			sl.AssignedNodeIDs = []string{}
		}
		if sl.State == "" {
			sl.State = "hunting"
		}
		s.slots[i] = sl
	}
	out := append([]SlotSpec(nil), s.slots...)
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
		var out []TailscaleDeviceView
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
	if s.tailscale == nil || !s.tailscale.Configured() {
		return []TailscaleDeviceView{}, nil
	}
	devs, err := s.tailscale.ListDevices(ctx)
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
			Addresses:     d.Addresses,
			Tags:          d.Tags,
			Authorized:    d.Authorized,
			Ephemeral:     d.IsEphemeral,
			Online:        d.ConnectedToCP,
			LastSeen:      d.LastSeen,
			ClientVersion: d.ClientVersion,
		})
	}
	return out, nil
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

	mintTS := func() (tailscale.BootstrapParams, error) {
		params := baseTSParams
		if req.JoinTailscale && s.tailscale != nil && s.tailscale.Configured() {
			mk, err := s.tailscale.MintAuthKey(ctx, tailscale.MintKeyRequest{
				Description:   fmt.Sprintf("gpufleet %s (%s)", req.Name, req.Provider),
				Tags:          req.TailscaleTags,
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

	switch strings.ToLower(req.Provider) {
	case "autodl":
		if s.autodl == nil || !s.autodl.Configured() {
			return ProvisionResponse{}, fmt.Errorf("autodl developer token not configured")
		}
		bal, err := s.autodl.GetWalletBalance(ctx)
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
			tsParams, err := mintTS()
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
		uuid, err := s.autodl.CreateInstancePro(ctx, autodl.CreateInstanceProRequest{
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
		if snap, snapErr := s.autodl.GetInstanceProSnapshot(ctx, uuid); snapErr == nil {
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
			if errors.Is(err, colab.ErrCircuitBreaker) {
				s.window.TripBreaker(err.Error())
				s.events.Publish("circuit_breaker", "colab", "", req.AssignToSlotID, "error", "Colab CLI tripped anti-risk circuit breaker", err.Error())
			} else {
				s.events.Publish("probe_unavailable", "colab", "", req.AssignToSlotID, "warn", "Colab CLI returned pool unavailable", err.Error())
			}
			return ProvisionResponse{}, err
		}
		rec.LastOutcome = "Session READY"
		s.window.RecordProbe(rec)

		if req.JoinTailscale {
			tsParams, mintErr := mintTS()
			if mintErr != nil {
				s.events.Publish("tailscale_warn", "colab", "colab:"+sess.Name, req.AssignToSlotID, "warn", "Colab Tailscale key mint failed", mintErr.Error())
			} else {
				pyBoot := tailscale.RenderColabPythonBootstrap(tsParams, tsParams.AuthKey == "")
				if _, execErr := s.colabCLI.ExecCode(ctx, sess.Name, pyBoot, 180); execErr != nil {
					s.events.Publish("tailscale_warn", "colab", "colab:"+sess.Name, req.AssignToSlotID, "warn", "Colab Tailscale userspace join failed", execErr.Error())
				} else {
					s.events.Publish("tailscale_ready", "colab", "colab:"+sess.Name, req.AssignToSlotID, "info", "Colab joined tailnet via userspace-networking", tsHostname)
				}
			}
		}

		node := Node{
			ID:           "colab:" + sess.Name,
			Name:         sess.Name,
			Provider:     "colab",
			ProviderID:   sess.Endpoint,
			SlotID:       req.AssignToSlotID,
			Role:         req.Role,
			Status:       "running",
			GPUModel:     "Colab " + sess.Hardware,
			GPUCount:     1,
			VRAMGB:       estimateColabVRAM(sess.Hardware),
			Region:       "colab-managed",
			MachineShape: sess.MachineShape,
			Currency:     "CU",
			Keepalive:    KeepaliveNodeState{Enabled: true, State: "INIT"},
			Tailscale: TailscaleNodeState{
				Enabled:  req.JoinTailscale,
				Hostname: tsHostname,
				Mode:     "userspace",
			},
			CreatedAt: utcISO(s.nowFn()),
		}
		s.mu.Lock()
		s.nodes[node.ID] = &node
		s.mu.Unlock()
		s.saveState()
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
		if nodeCopy.Provider != "autodl" || s.autodl == nil {
			return ActionResponse{}, fmt.Errorf("power_off supported on AutoDL instances")
		}
		if err := s.autodl.PowerOffInstancePro(ctx, nodeCopy.ProviderID); err != nil {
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
		if nodeCopy.Provider != "autodl" || s.autodl == nil {
			return ActionResponse{}, fmt.Errorf("power_on supported on AutoDL instances")
		}
		if _, err := s.autodl.PowerOnInstancePro(ctx, nodeCopy.ProviderID, ""); err != nil {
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
		var steps []string
		if nodeCopy.Provider == "autodl" {
			if s.autodl == nil {
				return ActionResponse{}, fmt.Errorf("autodl client unavailable")
			}
			var err error
			poll := time.Duration(max(1, s.cfg.AutoDL.PollIntervalSec)) * time.Second
			steps, err = s.autodl.SafeReleaseInstancePro(ctx, nodeCopy.ProviderID, poll, func(step string) {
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
		if nodeCopy.Tailscale.DeviceID != "" && s.tailscale != nil && s.tailscale.Configured() {
			if err := s.tailscale.DeleteDevice(ctx, nodeCopy.Tailscale.DeviceID); err == nil {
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
		if nodeCopy.Provider != "colab" || s.colabCLI == nil || s.tailscale == nil || !s.tailscale.Configured() {
			return ActionResponse{}, fmt.Errorf("rejoin_tailscale requires configured Colab CLI and Tailscale OAuth")
		}
		mk, err := s.tailscale.MintAuthKey(ctx, tailscale.MintKeyRequest{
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
		filtered := s.slots[i].AssignedNodeIDs[:0]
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

// Reconcile evaluates all desired SlotSpecs, prunes dead node references, and runs the ordered candidate waterfall.
func (s *Service) Reconcile(ctx context.Context) ReconcileResult {
	now := s.nowFn()
	nowStr := utcISO(now)
	if !s.demoMode {
		_ = s.syncLiveNodes(ctx)
	}

	var actions []string
	s.mu.Lock()
	slots := append([]SlotSpec(nil), s.slots...)
	s.mu.Unlock()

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
	if !s.demoMode && s.colabCLI != nil {
		if u, err := s.colabCLI.Usage(ctx); err == nil {
			colabUsage = u
			hasColabUsage = true
		}
	}

	windowAllowed := s.demoMode || s.window.AllowWindow(now)
	var probedColabThisPass bool

	for idx, sl := range slots {
		// Prune released/lost node IDs and auto-match nodes tagged with SlotID.
		s.mu.RLock()
		var validIDs []string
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

		sl.AssignedNodeIDs = validIDs
		if len(validIDs) >= max(1, sl.TargetCount) {
			sl.State = "satisfied"
			sl.LastError = ""
			slots[idx] = sl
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

		var provisioned bool
		var lastErr string
		for _, cand := range sl.Candidates {
			switch strings.ToLower(cand.Provider) {
			case "colab":
				if !windowAllowed || s.colabCLI == nil {
					continue
				}
				if hasColabUsage && colabUsage.BalanceCU < s.cfg.Colab.MinBalanceCU {
					lastErr = fmt.Sprintf("Colab CU %.2f below floor %.2f", colabUsage.BalanceCU, s.cfg.Colab.MinBalanceCU)
					continue
				}
				probedColabThisPass = true
				sessName := sl.ID + "-colab"
				resp, err := s.Provision(ctx, ProvisionRequest{
					Provider:       "colab",
					Name:           sessName,
					Role:           sl.Role,
					GPUSpec:        cand.GPU,
					HighMem:        cand.HighMem,
					JoinTailscale:  sl.JoinTailscale,
					AssignToSlotID: sl.ID,
				})
				if err == nil {
					sl.AssignedNodeIDs = append(sl.AssignedNodeIDs, resp.Node.ID)
					sl.State = "satisfied"
					sl.LastError = ""
					actions = append(actions, "provisioned:"+resp.Node.ID)
					provisioned = true
				} else {
					lastErr = err.Error()
					if errors.Is(err, colab.ErrCircuitBreaker) {
						windowAllowed = false
					}
				}
			case "autodl":
				if s.autodl == nil || !s.autodl.Configured() {
					continue
				}
				if err := s.checkAutoDLStockAndPrice(ctx, cand); err != nil {
					lastErr = err.Error()
					continue
				}
				instName := sl.ID + "-autodl"
				resp, err := s.Provision(ctx, ProvisionRequest{
					Provider:         "autodl",
					Name:             instName,
					Role:             sl.Role,
					GPUSpec:          cand.GPU,
					Region:           cand.Region,
					ImageUUID:        cand.ImageUUID,
					MaxPriceYuanHr:   cand.MaxPriceYuan,
					JoinTailscale:    sl.JoinTailscale,
					AssignToSlotID:   sl.ID,
				})
				if err == nil {
					sl.AssignedNodeIDs = append(sl.AssignedNodeIDs, resp.Node.ID)
					sl.State = "satisfied"
					sl.LastError = ""
					actions = append(actions, "provisioned:"+resp.Node.ID)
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

func (s *Service) checkAutoDLStockAndPrice(ctx context.Context, cand CandidateSpec) error {
	regions := s.cfg.AutoDL.DefaultRegions
	if cand.Region != "" {
		regions = []string{cand.Region}
	}
	var priceMaxMilli int
	if cand.MaxPriceYuan > 0 {
		priceMaxMilli = int(cand.MaxPriceYuan * 1000)
	}
	items, err := s.autodl.ScanRegionsStock(ctx, regions, autodl.RegionGPUStockRequest{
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
