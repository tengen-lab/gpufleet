package fleet

import (
	"time"

	"github.com/tengen-lab/gpufleet/internal/colab"
)

// Overview mirrors GET /api/v1/overview in docs/architecture-and-api.md.
type Overview struct {
	UpdatedAt string          `json:"updated_at"`
	DemoMode  bool            `json:"demo_mode"`
	BurnRate  BurnRateSummary `json:"burn_rate"`
	Counts    CountsSummary   `json:"counts"`
	Colab     ColabOverview   `json:"colab"`
	AutoDL    AutoDLOverview  `json:"autodl"`
	Tailscale TailOverview    `json:"tailscale"`
}

// BurnRateSummary aggregates hourly CNY and Colab CU expenditure.
type BurnRateSummary struct {
	CNYPerHour     float64 `json:"cny_per_hour"`
	ColabCUPerHour float64 `json:"colab_cu_per_hour"`
}

// CountsSummary summarizes active fleet inventory.
type CountsSummary struct {
	OnlineNodes       int `json:"online_nodes"`
	TotalNodes        int `json:"total_nodes"`
	DesiredSlots      int `json:"desired_slots"`
	SatisfiedSlots    int `json:"satisfied_slots"`
	HealthyKeepalives int `json:"healthy_keepalives"`
	TailnetOnline     int `json:"tailnet_online"`
	TotalVRAMGB       int `json:"total_vram_gb"`
}

// ColabOverview reports Colab CLI balance and risk-control pacing status.
type ColabOverview struct {
	Channel               string  `json:"channel"`
	Configured            bool    `json:"configured"`
	AuthStatus            string  `json:"auth_status,omitempty"`
	AuthMessage           string  `json:"auth_message,omitempty"`
	BalanceCU             float64 `json:"balance_cu"`
	RateCUPerHr           float64 `json:"rate_cu_per_hr"`
	ActiveAssignments     int     `json:"active_assignments"`
	MaxActiveSessions     int     `json:"max_active_sessions"`
	ReservedSlots         int     `json:"reserved_slots"`
	CircuitBreakerTripped bool    `json:"circuit_breaker_tripped"`
	CircuitBreakerReason  string  `json:"circuit_breaker_reason"`
	WindowIndex           int     `json:"window_index"`
	NextWindowAt          string  `json:"next_window_at"`
	PacingGridSec         int     `json:"pacing_grid_sec"`
	MinProbeGapSec        int     `json:"min_probe_gap_sec"`
}

// AutoDLOverview reports AutoDL balance in Yuan alongside exact milli-yuan figures.
type AutoDLOverview struct {
	Channel          string  `json:"channel"`
	Configured       bool    `json:"configured"`
	AvailableYuan    float64 `json:"available_yuan"`
	AssetsMilliYuan  int64   `json:"assets_milli_yuan"`
	BlockedMilliYuan int64   `json:"blocked_milli_yuan"`
	VoucherYuan      float64 `json:"voucher_yuan"`
	ActiveInstances  int     `json:"active_instances"`
}

// TailOverview summarizes Tailscale OAuth v2 control-plane state.
type TailOverview struct {
	Channel          string `json:"channel"`
	Configured       bool   `json:"configured"`
	Tailnet          string `json:"tailnet"`
	OnlineGPUDevices int    `json:"online_gpu_devices"`
}

// Node unifies Colab and AutoDL compute nodes under a single model.
type Node struct {
	ID            string             `json:"id"`
	Name          string             `json:"name"`
	Provider      string             `json:"provider"` // "colab" | "autodl"
	ProviderID    string             `json:"provider_id"`
	SlotID        string             `json:"slot_id,omitempty"`
	Role          string             `json:"role"`
	Status        string             `json:"status"` // starting | running | shutting_down | shutdown | degraded | lost
	GPUModel      string             `json:"gpu_model"`
	GPUCount      int                `json:"gpu_count"`
	VRAMGB        int                `json:"vram_gb"`
	Region        string             `json:"region"`
	MachineShape  string             `json:"machine_shape"`
	CostPerHour   float64            `json:"cost_per_hour"`
	Currency      string             `json:"currency"` // "CU" | "CNY"
	SSHCommand    string             `json:"ssh_command,omitempty"`
	JupyterURL    string             `json:"jupyter_url,omitempty"`
	Keepalive     KeepaliveNodeState `json:"keepalive"`
	Tailscale     TailscaleNodeState `json:"tailscale"`
	LifecycleStep string             `json:"lifecycle_step,omitempty"`
	CreatedAt     string             `json:"created_at"`
}

// KeepaliveNodeState holds dual-channel heartbeat metadata for a Node.
type KeepaliveNodeState struct {
	Enabled             bool   `json:"enabled"`
	State               string `json:"state"`
	LastLSAt            string `json:"last_ls_at,omitempty"`
	LastExecAt          string `json:"last_exec_at,omitempty"`
	LSOKCount           int    `json:"ls_ok_count"`
	ExecOKCount         int    `json:"exec_ok_count"`
	ConsecutiveFailures int    `json:"consecutive_failures"`
	LostStreak          int    `json:"lost_streak"`
	LastError           string `json:"last_error,omitempty"`
}

// TailscaleNodeState tracks container userspace-networking membership on the tailnet.
type TailscaleNodeState struct {
	Enabled    bool   `json:"enabled"`
	IP         string `json:"ip,omitempty"`
	Hostname   string `json:"hostname,omitempty"`
	DeviceID   string `json:"device_id,omitempty"`
	Online     bool   `json:"online"`
	Mode       string `json:"mode,omitempty"` // "userspace" | "kernel"
	Relay      string `json:"relay,omitempty"`
	LastSeenAt string `json:"last_seen_at,omitempty"`
}

// CandidateSpec declares one ordered provider choice inside a SlotSpec.
type CandidateSpec struct {
	Provider     string  `json:"provider"`
	GPU          string  `json:"gpu"`
	Region       string  `json:"region,omitempty"`
	HighMem      bool    `json:"high_mem,omitempty"`
	MaxPriceYuan float64 `json:"max_price_yuan,omitempty"`
	ImageUUID    string  `json:"image_uuid,omitempty"`
}

// SlotSpec declares desired compute capacity and fallback order.
type SlotSpec struct {
	ID                string          `json:"id"`
	Role              string          `json:"role"`
	Priority          int             `json:"priority,omitempty"`
	ReserveColabQuota bool            `json:"reserve_colab_quota,omitempty"`
	TargetCount       int             `json:"target_count"`
	Candidates        []CandidateSpec `json:"candidates"`
	JoinTailscale     bool            `json:"join_tailscale"`
	KeepaliveEnabled  bool            `json:"keepalive_enabled"`
	AssignedNodeIDs   []string        `json:"assigned_node_ids"`
	State             string          `json:"state"` // satisfied | hunting | degraded | paused
	LastAttemptAt     string          `json:"last_attempt_at,omitempty"`
	LastError         string          `json:"last_error,omitempty"`
}

// AutoDLAuthView exposes AutoDL API key health without revealing secrets.
type AutoDLAuthView struct {
	Status        string  `json:"status"` // ok | unconfigured | invalid
	Configured    bool    `json:"configured"`
	AvailableYuan float64 `json:"available_yuan,omitempty"`
	Message       string  `json:"message,omitempty"`
}

// TailscaleAuthView exposes Tailscale OAuth health without revealing secrets.
type TailscaleAuthView struct {
	Status     string `json:"status"` // ok | unconfigured | invalid
	Configured bool   `json:"configured"`
	Tailnet    string `json:"tailnet"`
	Message    string `json:"message,omitempty"`
}

// ProvidersAuthResponse backs GET /api/v1/providers/auth.
type ProvidersAuthResponse struct {
	Colab     colab.ReauthStatus `json:"colab"`
	AutoDL    AutoDLAuthView     `json:"autodl"`
	Tailscale TailscaleAuthView  `json:"tailscale"`
}

// UpdateCredentialsRequest hot-rotates AutoDL or Tailscale credentials in memory via PUT /api/v1/providers/credentials.
type UpdateCredentialsRequest struct {
	AutoDLToken           string `json:"autodl_token,omitempty"`
	TailscaleClientID     string `json:"tailscale_client_id,omitempty"`
	TailscaleClientSecret string `json:"tailscale_client_secret,omitempty"`
	TailscaleTailnet      string `json:"tailscale_tailnet,omitempty"`
}

// StockEntry enriches autodl stock results with inspection timestamps.
type StockEntry struct {
	Region       string `json:"region"`
	GPUModel     string `json:"gpu_model"`
	SpecUUIDHint string `json:"spec_uuid_hint,omitempty"`
	IdleGPUs     int    `json:"idle_gpus"`
	TotalGPUs    int    `json:"total_gpus"`
	ChipCorp     string `json:"chip_corp,omitempty"`
	CPUArch      string `json:"cpu_arch,omitempty"`
	CheckedAt    string `json:"checked_at"`
}

// ColabProbeEntry mirrors Colab pool probe history.
type ColabProbeEntry struct {
	GPU         string `json:"gpu"`
	HighMem     bool   `json:"high_mem"`
	LastProbeAt string `json:"last_probe_at"`
	LastOutcome string `json:"last_outcome"`
	ElapsedMS   int64  `json:"elapsed_ms"`
}

// PoolsStockResponse backs GET /api/v1/pools/stock.
type PoolsStockResponse struct {
	CheckedAt   string            `json:"checked_at"`
	AutoDLStock []StockEntry      `json:"autodl_stock"`
	ColabProbes []ColabProbeEntry `json:"colab_probes"`
}

// ProvisionRequest backs POST /api/v1/nodes/provision.
type ProvisionRequest struct {
	Provider         string   `json:"provider"`
	Name             string   `json:"name"`
	Role             string   `json:"role"`
	GPUSpec          string   `json:"gpu_spec"`
	Region           string   `json:"region,omitempty"`
	ImageUUID        string   `json:"image_uuid,omitempty"`
	MaxPriceYuanHr   float64  `json:"max_price_yuan_per_hr,omitempty"`
	HighMem          bool     `json:"high_mem,omitempty"`
	JoinTailscale    bool     `json:"join_tailscale"`
	TailscaleTags    []string `json:"tailscale_tags,omitempty"`
	BootstrapCmd     string   `json:"bootstrap_cmd,omitempty"`
	AssignToSlotID   string   `json:"slot_id,omitempty"`
}

// ProvisionResponse returns the created node and rendered bootstrap command.
type ProvisionResponse struct {
	OK              bool   `json:"ok"`
	Node            Node   `json:"node"`
	BootstrapScript string `json:"bootstrap_script,omitempty"`
}

// ActionRequest backs POST /api/v1/nodes/{id}/action.
type ActionRequest struct {
	Action string `json:"action"` // power_on | power_off | safe_release | ping_keepalive | rejoin_tailscale
}

// ActionResponse returns updated node state and executed lifecycle trace steps.
type ActionResponse struct {
	OK     bool     `json:"ok"`
	Action string   `json:"action"`
	Node   *Node    `json:"node,omitempty"`
	Steps  []string `json:"steps,omitempty"`
}

// TailscaleDeviceView exposes Tailscale devices with convenience IPv4 field.
type TailscaleDeviceView struct {
	ID            string   `json:"id"`
	NodeID        string   `json:"nodeId"`
	Name          string   `json:"name"`
	Hostname      string   `json:"hostname"`
	IP            string   `json:"ip"`
	Addresses     []string `json:"addresses"`
	Tags          []string `json:"tags"`
	Authorized    bool     `json:"authorized"`
	Ephemeral     bool     `json:"ephemeral"`
	Online        bool     `json:"online"`
	LastSeen      string   `json:"last_seen"`
	ClientVersion string   `json:"client_version"`
}

// ReconcileResult reports actions executed during one reconciliation pass.
type ReconcileResult struct {
	OK           bool     `json:"ok"`
	ReconciledAt string   `json:"reconciled_at"`
	Actions      []string `json:"actions"`
}

// FleetEvent represents a single event stored in the ring buffer and emitted over SSE.
type FleetEvent struct {
	ID       int64  `json:"id"`
	TS       string `json:"ts"`
	Kind     string `json:"kind"`
	Provider string `json:"provider,omitempty"`
	NodeID   string `json:"node_id,omitempty"`
	SlotID   string `json:"slot_id,omitempty"`
	Level    string `json:"level"` // info | warn | error
	Message  string `json:"message"`
	Detail   string `json:"detail,omitempty"`
}

func utcISO(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

func nonNilSlice[T any](xs []T) []T {
	if xs == nil {
		return []T{}
	}
	return xs
}

func cloneSliceNonNil[T any](xs []T) []T {
	out := make([]T, len(xs))
	copy(out, xs)
	return out
}
