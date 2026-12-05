package fleet

import (
	"context"
	"testing"
	"time"

	"github.com/tengen-lab/gpufleet/internal/autodl"
	"github.com/tengen-lab/gpufleet/internal/colab"
	"github.com/tengen-lab/gpufleet/internal/config"
	"github.com/tengen-lab/gpufleet/internal/tailscale"
)

type stubColab struct {
	usage     colab.UsageInfo
	sessions  []colab.SessionInfo
	orphan    *colab.SessionInfo
	createErr error
	onCreate  func() (colab.SessionInfo, error)
	stopped   []string
	adoptedN  int
}

func (s *stubColab) Usage(context.Context) (colab.UsageInfo, error) { return s.usage, nil }
func (s *stubColab) Sessions(context.Context) ([]colab.SessionInfo, error) { return s.sessions, nil }
func (s *stubColab) CreateSession(context.Context, colab.CreateSessionRequest) (colab.SessionInfo, error) {
	if s.onCreate != nil {
		return s.onCreate()
	}
	return colab.SessionInfo{}, s.createErr
}
func (s *stubColab) AdoptOrphanSession(_ context.Context, sessionName string, allowedGPUs []string) (*colab.SessionInfo, error) {
	if s.orphan == nil {
		return nil, nil
	}
	for _, g := range allowedGPUs {
		if g == s.orphan.Hardware {
			s.adoptedN++
			cp := *s.orphan
			cp.Name = sessionName
			cp.Orphan = false
			s.orphan = nil
			s.sessions = append(s.sessions, cp)
			return &cp, nil
		}
	}
	return nil, nil
}
func (s *stubColab) ListDir(context.Context, string, string) (string, error) { return "content/", nil }
func (s *stubColab) ExecCode(context.Context, string, string, int) (string, error) { return "KEEPALIVE_OK", nil }
func (s *stubColab) StopSession(_ context.Context, name string) error {
	s.stopped = append(s.stopped, name)
	return nil
}

type stubAutoDL struct {
	bal         autodl.WalletBalance
	stock       []autodl.GPUStockItem
	createdCmd  string
	releasedID  string
	instances   []autodl.InstanceProSummary
}

func (a *stubAutoDL) Configured() bool { return true }
func (a *stubAutoDL) GetWalletBalance(context.Context) (autodl.WalletBalance, error) { return a.bal, nil }
func (a *stubAutoDL) ListAllInstancesPro(context.Context) ([]autodl.InstanceProSummary, error) { return a.instances, nil }
func (a *stubAutoDL) GetInstanceProSnapshot(context.Context, string) (autodl.InstanceProSnapshot, error) {
	return autodl.InstanceProSnapshot{
		RegionSign:           "westDC2",
		PaygPrice:            2680,
		SnapshotGPUAliasName: "RTX 4090",
		SSHCommand:           "ssh -p 33000 root@connect.example",
	}, nil
}
func (a *stubAutoDL) CreateInstancePro(_ context.Context, req autodl.CreateInstanceProRequest) (string, error) {
	a.createdCmd = req.StartCommand
	a.instances = []autodl.InstanceProSummary{{
		UUID: "pro-new-1", Name: req.InstanceName, RegionSign: "westDC2", Status: "running",
		ReqGPUAmount: 1, GPUSpecUUID: req.GPUSpecUUID, PaygPrice: 2680, SnapshotGPUAliasName: "RTX 4090",
	}}
	return "pro-new-1", nil
}
func (a *stubAutoDL) PowerOnInstancePro(context.Context, string, string) (autodl.PowerOnResponse, error) {
	return autodl.PowerOnResponse{Description: "ok"}, nil
}
func (a *stubAutoDL) PowerOffInstancePro(context.Context, string) error { return nil }
func (a *stubAutoDL) SafeReleaseInstancePro(_ context.Context, uuid string, _ time.Duration, cb func(string)) ([]string, error) {
	a.releasedID = uuid
	a.instances = nil
	if cb != nil {
		cb("power_off")
		cb("shutdown")
		cb("released")
	}
	return []string{"power_off", "shutdown", "released"}, nil
}
func (a *stubAutoDL) ScanRegionsStock(context.Context, []string, autodl.RegionGPUStockRequest) ([]autodl.GPUStockItem, error) {
	return a.stock, nil
}

type stubTailscale struct {
	minted    int
	deletedID string
}

func (ts *stubTailscale) Configured() bool { return true }
func (ts *stubTailscale) MintAuthKey(context.Context, tailscale.MintKeyRequest) (tailscale.MintedKey, error) {
	ts.minted++
	return tailscale.MintedKey{ID: "k-1", Key: "tskey-auth-ephemeral-1", Ephemeral: true}, nil
}
func (ts *stubTailscale) ListDevices(context.Context) ([]tailscale.Device, error) {
	return []tailscale.Device{{
		ID: "ts-dev-1", Hostname: "gpufleet-autodl-slot-actor-autodl", Addresses: []string{"100.80.10.5"}, ConnectedToCP: true, IsEphemeral: true,
	}}, nil
}
func (ts *stubTailscale) DeleteDevice(_ context.Context, id string) error {
	ts.deletedID = id
	return nil
}

func TestWaterfallFallbackAndSafeReleaseCleansTailscale(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.StateFile = ""
	cfg.Slots = []config.SlotConfig{{
		ID:               "slot-actor",
		Role:             "actor",
		TargetCount:      1,
		JoinTailscale:    true,
		KeepaliveEnabled: true,
		Candidates: []config.CandidateConfig{
			{Provider: "colab", GPU: "G4"},
			{Provider: "autodl", GPU: "v-48g", Region: "westDC2", MaxPriceYuan: 2.8},
		},
	}}

	c := &stubColab{usage: colab.UsageInfo{BalanceCU: 1500}, createErr: colab.ErrPoolUnavailable}
	a := &stubAutoDL{
		bal:   autodl.WalletBalance{Assets: 200000},
		stock: []autodl.GPUStockItem{{Region: "westDC2", GPUModel: "RTX 4090", SpecUUIDHint: "v-48g", IdleGPUs: 12, TotalGPUs: 100}},
	}
	ts := &stubTailscale{}

	svc := NewService(ServiceDeps{Config: cfg, Colab: c, AutoDL: a, Tailscale: ts})
	res := svc.Reconcile(context.Background())
	if len(res.Actions) != 1 || res.Actions[0] != "provisioned:autodl:pro-new-1" {
		t.Fatalf("unexpected reconcile actions: %+v", res)
	}
	if ts.minted != 1 {
		t.Fatalf("expected ephemeral tailscale key minted once, got %d", ts.minted)
	}
	if a.createdCmd == "" {
		t.Fatalf("expected userspace tailscale bootstrap injected into AutoDL start_command")
	}

	nodes := svc.Nodes(context.Background())
	if len(nodes) != 1 || nodes[0].Tailscale.IP != "100.80.10.5" || nodes[0].CostPerHour != 2.68 {
		t.Fatalf("unexpected synced nodes: %+v", nodes)
	}

	act, err := svc.NodeAction(context.Background(), "autodl:pro-new-1", "safe_release")
	if err != nil {
		t.Fatalf("SafeRelease action: %v", err)
	}
	if !act.OK || a.releasedID != "pro-new-1" || ts.deletedID != "ts-dev-1" {
		t.Fatalf("expected AutoDL safe release + Tailscale device deletion, act=%+v released=%q deleted=%q", act, a.releasedID, ts.deletedID)
	}
}

func TestPriorityQuotaReservationAndOrphanAdoption(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.StateFile = ""
	cfg.Colab.MaxActiveSessions = 3
	// Place lower-priority actor BEFORE high-priority learner to ensure Priority sorting & quota reservation work!
	cfg.Slots = []config.SlotConfig{
		{
			ID:          "slot-actor",
			Role:        "actor",
			Priority:    20,
			TargetCount: 1,
			Candidates: []config.CandidateConfig{
				{Provider: "colab", GPU: "L4"},
				{Provider: "autodl", GPU: "v-48g", Region: "westDC2", MaxPriceYuan: 2.9},
			},
		},
		{
			ID:                "slot-learner",
			Role:              "learner",
			Priority:          100,
			ReserveColabQuota: true,
			TargetCount:       1,
			Candidates: []config.CandidateConfig{
				{Provider: "colab", GPU: "G4"},
				{Provider: "colab", GPU: "A100", HighMem: true},
			},
		},
	}

	c := &stubColab{
		usage:     colab.UsageInfo{BalanceCU: 1800, ActiveAssignments: 2},
		createErr: colab.ErrPoolUnavailable,
		orphan:    &colab.SessionInfo{Endpoint: "ep-g4-orphan", Hardware: "G4", MachineShape: "Standard", Orphan: true},
	}
	a := &stubAutoDL{
		bal:   autodl.WalletBalance{Assets: 200000},
		stock: []autodl.GPUStockItem{{Region: "westDC2", GPUModel: "RTX 4090", SpecUUIDHint: "v-48g", IdleGPUs: 5, TotalGPUs: 64}},
	}
	svc := NewService(ServiceDeps{Config: cfg, Colab: c, AutoDL: a})
	res := svc.Reconcile(context.Background())

	if c.adoptedN != 1 {
		t.Fatalf("expected high-priority learner to adopt orphan G4 cleanly, actions=%v", res.Actions)
	}
	// After learner was satisfied by adopting orphan (now 2 active + 1 still counted from existing?), wait:
	// In this scenario ActiveAssignments=2 included the orphan, so once learner satisfied (reservedUnsatisfied=0),
	// or if learner had NOT adopted orphan (active=2, reservedUnsatisfied=1 => allowed=2 for actor), actor falls back to AutoDL!
	slots := svc.Slots()
	if slots[0].ID != "slot-learner" || slots[0].State != "satisfied" {
		t.Fatalf("expected slot-learner sorted first and satisfied, got %+v", slots)
	}

	// Now test strict reservation when learner is unsatisfied and active=2/3: actor must skip Colab & use AutoDL!
	cfg2 := cfg
	c2 := &stubColab{
		usage:     colab.UsageInfo{BalanceCU: 1800, ActiveAssignments: 2},
		createErr: colab.ErrPoolUnavailable,
	}
	a2 := &stubAutoDL{
		bal:   autodl.WalletBalance{Assets: 200000},
		stock: []autodl.GPUStockItem{{Region: "westDC2", GPUModel: "RTX 4090", SpecUUIDHint: "v-48g", IdleGPUs: 5, TotalGPUs: 64}},
	}
	svc2 := NewService(ServiceDeps{Config: cfg2, Colab: c2, AutoDL: a2})
	res2 := svc2.Reconcile(context.Background())
	if len(res2.Actions) != 1 || res2.Actions[0] != "provisioned:autodl:pro-new-1" {
		t.Fatalf("expected slot-actor to fall back to AutoDL due to reserved Colab quota, actions=%v", res2.Actions)
	}
}

func TestPost503ReconcileAdoptsGhostAllocation(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.StateFile = ""
	cfg.Colab.Post503ReconcileSec = 18
	cfg.Slots = []config.SlotConfig{{
		ID:          "slot-learner",
		Role:        "learner",
		Priority:    100,
		TargetCount: 1,
		Candidates:  []config.CandidateConfig{{Provider: "colab", GPU: "G4"}},
	}}

	now := time.Unix(1700000000, 0)
	var waited []time.Duration
	c := &stubColab{usage: colab.UsageInfo{BalanceCU: 1800}}
	c.onCreate = func() (colab.SessionInfo, error) {
		now = now.Add(31 * time.Second)
		// Ghost allocation appears server-side right around the 503 timeout.
		c.orphan = &colab.SessionInfo{Endpoint: "ep-g4-ghost", Hardware: "G4", MachineShape: "Standard", Orphan: true}
		return colab.SessionInfo{}, colab.ErrPoolUnavailable
	}

	svc := NewService(ServiceDeps{
		Config:  cfg,
		Colab:   c,
		NowFunc: func() time.Time { return now },
		Post503Wait: func(_ context.Context, d time.Duration) error {
			waited = append(waited, d)
			return nil
		},
	})
	res := svc.Reconcile(context.Background())
	if len(waited) != 1 || waited[0] != 18*time.Second {
		t.Fatalf("expected 18s post-503 reconcile sleep, got %v", waited)
	}
	if c.adoptedN != 1 || len(res.Actions) != 1 || res.Actions[0] != "adopted_post_503:colab:slot-learner-colab" {
		t.Fatalf("expected post-503 ghost adoption, adopted=%d actions=%v", c.adoptedN, res.Actions)
	}
}
