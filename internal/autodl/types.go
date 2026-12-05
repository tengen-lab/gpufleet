package autodl

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const DefaultBaseURL = "https://api.autodl.com"

// DefaultRegions lists commonly used AutoDL datacenters documented in ESD/Pro appendices.
var DefaultRegions = []string{
	"westDC2",
	"westDC3",
	"beijingDC1",
	"beijingDC2",
	"beijingDC4",
	"neimengDC1",
	"neimengDC3",
	"foshanDC1",
	"chongqingDC1",
	"yangzhouDC1",
}

// GPUCatalogEntry maps between ESD/stock display names and Instance Pro `gpu_spec_uuid` values.
type GPUCatalogEntry struct {
	DisplayName  string
	ProSpecUUID  string
	VRAMGB       int
	TypicalYuanH float64
}

// KnownGPUs maps common AutoDL GPU models across Instance Pro and ESD naming conventions.
var KnownGPUs = []GPUCatalogEntry{
	{DisplayName: "RTX 4090", ProSpecUUID: "v-48g", VRAMGB: 48, TypicalYuanH: 2.68},
	{DisplayName: "RTX 4090D", ProSpecUUID: "4090D", VRAMGB: 24, TypicalYuanH: 1.78},
	{DisplayName: "RTX PRO 6000", ProSpecUUID: "pro6000-p", VRAMGB: 96, TypicalYuanH: 4.90},
	{DisplayName: "RTX 5090", ProSpecUUID: "5090-p", VRAMGB: 32, TypicalYuanH: 3.10},
	{DisplayName: "RTX 4080 SUPER", ProSpecUUID: "v-32g-p", VRAMGB: 32, TypicalYuanH: 1.90},
	{DisplayName: "RTX 3090", ProSpecUUID: "v-48g-350w", VRAMGB: 48, TypicalYuanH: 1.65},
	{DisplayName: "H800", ProSpecUUID: "h800", VRAMGB: 80, TypicalYuanH: 8.50},
}

// SpecUUIDHint returns the matching Instance Pro `gpu_spec_uuid` for a display name if known.
func SpecUUIDHint(gpuModel string) string {
	norm := strings.ToLower(strings.TrimSpace(gpuModel))
	for _, entry := range KnownGPUs {
		if strings.ToLower(entry.DisplayName) == norm || strings.ToLower(entry.ProSpecUUID) == norm {
			return entry.ProSpecUUID
		}
	}
	switch {
	case strings.Contains(norm, "pro 6000") || strings.Contains(norm, "pro6000"):
		return "pro6000-p"
	case strings.Contains(norm, "5090"):
		return "5090-p"
	case strings.Contains(norm, "4090d"):
		return "4090D"
	case strings.Contains(norm, "4090"):
		return "v-48g"
	case strings.Contains(norm, "h800"):
		return "h800"
	case strings.Contains(norm, "3090"):
		return "v-48g-350w"
	case strings.Contains(norm, "4080"):
		return "v-32g-p"
	default:
		return ""
	}
}

// VRAMHintGB returns an estimated VRAM capacity in GB for an AutoDL GPU name or spec UUID.
func VRAMHintGB(modelOrSpec string) int {
	norm := strings.ToLower(strings.TrimSpace(modelOrSpec))
	for _, entry := range KnownGPUs {
		if strings.ToLower(entry.DisplayName) == norm || strings.ToLower(entry.ProSpecUUID) == norm {
			return entry.VRAMGB
		}
	}
	switch {
	case strings.Contains(norm, "pro6000") || strings.Contains(norm, "pro 6000"):
		return 96
	case strings.Contains(norm, "h800"):
		return 80
	case strings.Contains(norm, "48g") || strings.Contains(norm, "4090"):
		return 48
	case strings.Contains(norm, "5090") || strings.Contains(norm, "32g") || strings.Contains(norm, "v100"):
		return 32
	default:
		return 24
	}
}

// Sentinel domain errors classified from AutoDL API responses.
var (
	ErrRealNameRequired   = errors.New("autodl: real-name verification required (TORealName)")
	ErrEnterpriseRequired = errors.New("autodl: enterprise verification required for resource")
	ErrOutOfStock         = errors.New("autodl: requested GPU spec has no idle stock")
	ErrInvalidState       = errors.New("autodl: instance must be shutdown before operation")
	ErrBadParameter       = errors.New("autodl: request parameter rejected by backend")
	ErrRecordNotFound     = errors.New("autodl: resource not found")
)

// APIError captures AutoDL envelope errors plus HTTP status and classified sentinel cause.
type APIError struct {
	HTTPStatus int
	Code       string
	Message    string
	RequestID  string
	Cause      error
}

func (e *APIError) Error() string {
	base := fmt.Sprintf("autodl api error (http=%d code=%s): %s", e.HTTPStatus, e.Code, e.Message)
	if e.RequestID != "" {
		return base + " [request_id=" + e.RequestID + "]"
	}
	return base
}

func (e *APIError) Unwrap() error {
	return e.Cause
}

func classifyAPIError(status int, code, msg, reqID string) error {
	var cause error
	switch {
	case code == "TORealName" || strings.Contains(msg, "实名认证"):
		cause = ErrRealNameRequired
	case strings.Contains(msg, "企业认证") || strings.Contains(msg, "无当前资源访问权限"):
		cause = ErrEnterpriseRequired
	case strings.Contains(msg, "暂无库存"):
		cause = ErrOutOfStock
	case strings.Contains(msg, "关机状态") || strings.Contains(msg, "请先关机"):
		cause = ErrInvalidState
	case code == "RequestParameterIsWrong":
		cause = ErrBadParameter
	case code == "RecordNotFoundError":
		cause = ErrRecordNotFound
	}
	return &APIError{
		HTTPStatus: status,
		Code:       code,
		Message:    msg,
		RequestID:  reqID,
		Cause:      cause,
	}
}

type apiEnvelope struct {
	Code      string          `json:"code"`
	Msg       string          `json:"msg"`
	RequestID string          `json:"request_id"`
	Data      json.RawMessage `json:"data"`
}

// NullableTime decodes both AutoDL sql.NullTime objects (`{"Time":...,"Valid":bool}`) and plain strings/null.
type NullableTime struct {
	Time  string `json:"Time"`
	Valid bool   `json:"Valid"`
}

// UnmarshalJSON accepts either `{"Time":"...","Valid":true}`, a string timestamp, or null.
func (nt *NullableTime) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		nt.Time = ""
		nt.Valid = false
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		nt.Time = s
		nt.Valid = s != "" && !strings.HasPrefix(s, "0001-01-01")
		return nil
	}
	type alias NullableTime
	var obj alias
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	*nt = NullableTime(obj)
	return nil
}

// WalletBalance holds AutoDL account balance fields in milli-yuan (Yuan * 1000).
type WalletBalance struct {
	ID                       int64  `json:"id"`
	UID                      int64  `json:"uid"`
	Assets                   int64  `json:"assets"`
	BlockedAsset             int64  `json:"blocked_asset"`
	Accumulate               int64  `json:"accumulate"`
	VoucherBalance           int64  `json:"voucher_balance"`
	AvailableCouponNum       int    `json:"available_coupon_num"`
	ToExpireVoucherNum       int    `json:"to_expire_voucher_num"`
	ConditionalVoucherMilli  int64  `json:"certain_conditions_voucher_balance"`
	RemittanceCode           string `json:"remittance_code"`
	TotalRechargeAsset       int64  `json:"total_recharge_asset"`
	ExclusiveTransferAccount string `json:"exclusive_transfer_account"`
	CreatedAt                string `json:"created_at"`
	UpdatedAt                string `json:"updated_at"`
}

// AvailableYuan returns spendable cash balance excluding blocked assets (`(assets - blocked_asset) / 1000`).
func (w WalletBalance) AvailableYuan() float64 {
	avail := w.Assets - w.BlockedAsset
	if avail < 0 {
		avail = 0
	}
	return float64(avail) / 1000.0
}

// VoucherYuan converts voucher balance from milli-yuan to Yuan.
func (w WalletBalance) VoucherYuan() float64 {
	return float64(w.VoucherBalance) / 1000.0
}

// InstancePro status constants including undocumented transitional states observed in production.
const (
	StatusStarting     = "starting"
	StatusRunning      = "running"
	StatusShuttingDown = "shutting_down"
	StatusShutdown     = "shutdown"
)

// CreateInstanceProRequest creates a PAYG Instance Pro GPU container (auto-powers on).
type CreateInstanceProRequest struct {
	DataCenterList        []string `json:"data_center_list,omitempty"`
	ReqGPUAmount          int      `json:"req_gpu_amount"`
	ExpandSystemDiskByGB  int      `json:"expand_system_disk_by_gb"`
	GPUSpecUUID           string   `json:"gpu_spec_uuid"`
	ImageUUID             string   `json:"image_uuid"`
	CUDAVersionFrom       int      `json:"cuda_v_from"`
	InstanceName          string   `json:"instance_name,omitempty"`
	StartCommand          string   `json:"start_command,omitempty"`
}

// InstanceProSummary represents one entry from POST /api/v1/dev/instance/pro/list.
type InstanceProSummary struct {
	UUID                   string       `json:"uuid"`
	Name                   string       `json:"name"`
	MachineID              string       `json:"machine_id"`
	MachineAlias           string       `json:"machine_alias"`
	RegionSign             string       `json:"region_sign"`
	RegionName             string       `json:"region_name"`
	Status                 string       `json:"status"`
	SubStatus              string       `json:"sub_status"`
	StatusAt               string       `json:"status_at"`
	StartMode              string       `json:"start_mode"`
	ChargeType             string       `json:"charge_type"`
	ReqGPUAmount           int          `json:"req_gpu_amount"`
	GPUSpecUUID            string       `json:"gpu_spec_uuid"`
	PaygPrice              int64        `json:"payg_price"`
	OriginPayPrice         int64        `json:"origin_pay_price"`
	SnapshotGPUAliasName   string       `json:"snapshot_gpu_alias_name"`
	ImageUUID              string       `json:"image_uuid"`
	CreatedAt              string       `json:"created_at"`
	StartedAt              NullableTime `json:"started_at"`
	StoppedAt              NullableTime `json:"stopped_at"`
	ExpiredAt              NullableTime `json:"expired_at"`
}

// InstanceProUsage holds live telemetry from InstanceProSnapshot.
type InstanceProUsage struct {
	ContainerID             string  `json:"container_id"`
	ValidAt                 string  `json:"valid_at"`
	CPUUsagePercent         float64 `json:"cpu_usage_percent"`
	MemUsagePercent         float64 `json:"mem_usage_percent"`
	MemUsage                int64   `json:"mem_usage"`
	MemLimit                int64   `json:"mem_limit"`
	RootFSUsedSize          int64   `json:"root_fs_used_size"`
	RootFSTotalSize         int64   `json:"root_fs_total_size"`
	DataDiskTotalSize       int64   `json:"data_disk_total_size"`
	DataDiskUsedSize        int64   `json:"data_disk_used_size"`
	PullImageProgress       float64 `json:"pull_image_progress"`
	DownloadImageProgress   float64 `json:"download_image_progress"`
	DownloadOSSFileProgress float64 `json:"download_oss_file_progress"`
	IsNew                   bool    `json:"is_new"`
	Valid                   bool    `json:"valid"`
}

// InstanceProSnapshot contains SSH, Jupyter, port forwarding, and price details for one instance.
type InstanceProSnapshot struct {
	RegionSign             string           `json:"region_sign"`
	PaygPrice              int64            `json:"payg_price"`
	OriginPayPrice         int64            `json:"origin_pay_price"`
	SnapshotGPUAliasName   string           `json:"snapshot_gpu_alias_name"`
	ChipCorp               string           `json:"chip_corp"`
	CPUArch                string           `json:"cpu_arch"`
	UsageInfo              InstanceProUsage `json:"usage_info"`
	ExpandSystemDiskSize   int64            `json:"expand_system_disk_size"`
	SystemInitDiskSize     int64            `json:"system_init_disk_size"`
	SSHCommand             string           `json:"ssh_command"`
	ProxyHost              string           `json:"proxy_host"`
	RootPassword           string           `json:"root_password"`
	SSHPort                int              `json:"ssh_port"`
	JupyterToken           string           `json:"jupyter_token"`
	JupyterDomain          string           `json:"jupyter_domain"`
	Service6006Domain      string           `json:"service_6006_domain"`
	Service6006Port        int              `json:"service_6006_port"`
	Service6006Protocol    string           `json:"service_6006_port_protocol"`
	Service6008Domain      string           `json:"service_6008_domain"`
	Service6008Port        int              `json:"service_6008_port"`
	Service6008Protocol    string           `json:"service_6008_port_protocol"`
}

// PaygYuanPerHour converts milli-yuan payg_price to Yuan/hr.
func (s InstanceProSnapshot) PaygYuanPerHour() float64 {
	return float64(s.PaygPrice) / 1000.0
}

// PowerOnResponse captures `data.description` returned by POST /api/v1/dev/instance/pro/power_on.
type PowerOnResponse struct {
	Description string `json:"description"`
}

// PrivateImagePro represents a saved image returned by POST /api/v1/dev/instance/pro/image/private/list.
type PrivateImagePro struct {
	ImageUUID string `json:"image_uuid"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	ImageSize int64  `json:"image_size"`
	CreateAt  string `json:"create_at"`
}

// PrivateImageESD represents an image returned by POST /api/v1/dev/image/private/list.
type PrivateImageESD struct {
	ID        int64  `json:"id"`
	ImageUUID string `json:"image_uuid"`
	ImageName string `json:"image_name"`
}

// RegionGPUStockRequest queries available GPUs in a region via /api/v1/dev/machine/region/gpu_stock.
type RegionGPUStockRequest struct {
	RegionSign     string   `json:"region_sign"`
	CUDAVersionMin int      `json:"cuda_v_from,omitempty"`
	CUDAVersionMax int      `json:"cuda_v_to,omitempty"`
	GPUNames       []string `json:"gpu_name_set,omitempty"`
	MemoryMinGB    int      `json:"memory_size_from,omitempty"`
	MemoryMaxGB    int      `json:"memory_size_to,omitempty"`
	CPUMin         int      `json:"cpu_num_from,omitempty"`
	CPUMax         int      `json:"cpu_num_to,omitempty"`
	PriceMinMilli  int      `json:"price_from,omitempty"`
	PriceMaxMilli  int      `json:"price_to,omitempty"`
}

// GPUStockItem represents normalized GPU stock in one datacenter region.
type GPUStockItem struct {
	Region       string `json:"region"`
	GPUModel     string `json:"gpu_model"`
	SpecUUIDHint string `json:"spec_uuid_hint,omitempty"`
	IdleGPUs     int    `json:"idle_gpu_num"`
	TotalGPUs    int    `json:"total_gpu_num"`
	ChipCorp     string `json:"chip_corp,omitempty"`
	CPUArch      string `json:"cpu_arch,omitempty"`
}

// ESDContainerTemplate configures container scheduling for Elastic Deployment (ESD).
type ESDContainerTemplate struct {
	DCList                  []string `json:"dc_list"`
	GPUNameSet              []string `json:"gpu_name_set"`
	GPUNum                  int      `json:"gpu_num"`
	CUDAV                   int      `json:"cuda_v,omitempty"`
	CUDAFrom                int      `json:"cuda_v_from,omitempty"`
	CUDATo                  int      `json:"cuda_v_to,omitempty"`
	CPUNumFrom              int      `json:"cpu_num_from"`
	CPUNumTo                int      `json:"cpu_num_to"`
	MemorySizeFrom          int      `json:"memory_size_from"`
	MemorySizeTo            int      `json:"memory_size_to"`
	PriceFrom               int      `json:"price_from"`
	PriceTo                 int      `json:"price_to"`
	ImageUUID               string   `json:"image_uuid"`
	Cmd                     string   `json:"cmd"`
	CmdBeforeShutdown       string   `json:"cmd_before_shutdown,omitempty"`
	Service6006PortProtocol string   `json:"service_6006_port_protocol,omitempty"`
	Service6008PortProtocol string   `json:"service_6008_port_protocol,omitempty"`
}

// CreateDeploymentRequest creates an Elastic Deployment (requires enterprise verification).
type CreateDeploymentRequest struct {
	Name                string               `json:"name"`
	DeploymentType      string               `json:"deployment_type"`
	ReplicaNum          int                  `json:"replica_num,omitempty"`
	ParallelismNum      int                  `json:"parallelism_num,omitempty"`
	ReuseContainer      bool                 `json:"reuse_container,omitempty"`
	ReuseContainerScope string               `json:"reuse_container_scope,omitempty"`
	ContainerTemplate   ESDContainerTemplate `json:"container_template"`
}

// Deployment captures summary state returned by /api/v1/dev/deployment/list.
type Deployment struct {
	ID             int64                `json:"id"`
	UUID           string               `json:"uuid"`
	Name           string               `json:"name"`
	DeploymentType string               `json:"deployment_type"`
	Status         string               `json:"status"`
	ReplicaNum     int                  `json:"replica_num"`
	ParallelismNum int                  `json:"parallelism_num"`
	ReuseContainer bool                 `json:"reuse_container"`
	StartingNum    int                  `json:"starting_num"`
	RunningNum     int                  `json:"running_num"`
	FinishedNum    int                  `json:"finished_num"`
	ImageUUID      string               `json:"image_uuid"`
	Template       ESDContainerTemplate `json:"template"`
	CreatedAt      string               `json:"created_at"`
	UpdatedAt      string               `json:"updated_at"`
}

// DeploymentContainerInfo holds non-deprecated connection fields for an ESD container.
type DeploymentContainerInfo struct {
	SSHCommand        string `json:"ssh_command"`
	RootPassword      string `json:"root_password"`
	Service6006Port   string `json:"service_6006_port_url"`
	Service6008Port   string `json:"service_6008_port_url"`
}

// DeploymentContainer describes a container scheduled under an ESD deployment.
type DeploymentContainer struct {
	ID             int64                   `json:"id"`
	UUID           string                  `json:"uuid"`
	DataCenter     string                  `json:"data_center"`
	MachineID      string                  `json:"machine_id"`
	DeploymentUUID string                  `json:"deployment_uuid"`
	Status         string                  `json:"status"`
	GPUName        string                  `json:"gpu_name"`
	GPUNum         int                     `json:"gpu_num"`
	CPUNum         int                     `json:"cpu_num"`
	MemorySize     int64                   `json:"memory_size"`
	ImageUUID      string                  `json:"image_uuid"`
	Price          int64                   `json:"price"`
	Info           DeploymentContainerInfo `json:"info"`
	StartedAt      *string                 `json:"started_at"`
	StoppedAt      *string                 `json:"stopped_at"`
	CreatedAt      string                  `json:"created_at"`
}

// ContainerEvent captures one lifecycle transition on an ESD container.
type ContainerEvent struct {
	DeploymentContainerUUID string `json:"deployment_container_uuid"`
	Status                  string `json:"status"`
	CreatedAt               string `json:"created_at"`
}

// BlacklistEntry describes a blacklisted physical machine in AutoDL ESD.
type BlacklistEntry struct {
	MachineID   string `json:"machine_id"`
	DataCenter  string `json:"data_center"`
	ExpiredTime string `json:"expired_time"`
	Comment     string `json:"comment"`
}

// DDPOverview captures prepaid duration package balances (in seconds).
type DDPOverview struct {
	TotalSeconds   int64 `json:"total"`
	BalanceSeconds int64 `json:"balance"`
}

type pagedRequest struct {
	PageIndex int `json:"page_index"`
	PageSize  int `json:"page_size"`
	Offset    int `json:"offset,omitempty"`
}

type pagedList[T any] struct {
	List        []T `json:"list"`
	PageIndex   int `json:"page_index"`
	PageSize    int `json:"page_size"`
	Offset      int `json:"offset"`
	MaxPage     int `json:"max_page"`
	ResultTotal int `json:"result_total"`
}
