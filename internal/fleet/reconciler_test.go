package fleet

import (
	"context"
	"testing"
	"time"

	"github.com/zhiyue/gpufleet/internal/autodl"
	"github.com/zhiyue/gpufleet/internal/colab"
	"github.com/zhiyue/gpufleet/internal/config"
	"github.com/zhiyue/gpufleet/internal/tailscale"
)

type stubColab struct {
	usage colab.UsageInfo
	sessions []colab.SessionInfo
	createErr error
	stopped []string
}

func (s *stubColab) Usage(context.Context) (colab.UsageInfo, error) { return s.usage, nil }
func (s *stubColab) Sessions(context.Context) ([]colab.SessionInfo, error) { return s.sessions, nil }
func (s *stubColab) CreateSession(context.Context, colab.CreateSessionRequest) (colab.SessionInfo, error) {
	return colab.SessionInfo{}, s.createErr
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
