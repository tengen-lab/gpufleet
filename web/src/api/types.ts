// docs/architecture-and-api.md v1 契约的 TypeScript 映射。字段名与后端 JSON 一一对应，不做改名。

export type Provider = "colab" | "autodl";
export type NodeStatus = "starting" | "running" | "shutting_down" | "shutdown" | "degraded" | "lost";
export type LifecycleStep = "" | "power_off" | "shutting_down" | "shutdown" | "releasing" | "released";
export type NodeAction = "power_on" | "power_off" | "safe_release" | "ping_keepalive" | "rejoin_tailscale";
export type EventLevel = "debug" | "info" | "warn" | "error";

export interface Health {
  ok: boolean;
  version: string;
  uptime_sec: number;
  demo_mode: boolean;
}

export interface Overview {
  updated_at: string;
  demo_mode: boolean;
  burn_rate: { cny_per_hour: number; colab_cu_per_hour: number };
  counts: {
    online_nodes: number;
    total_nodes: number;
    desired_slots: number;
    satisfied_slots: number;
    healthy_keepalives: number;
    tailnet_online: number;
    total_vram_gb: number;
  };
  colab: {
    channel: string;
    configured: boolean;
    balance_cu: number;
    rate_cu_per_hr: number;
    active_assignments: number;
    circuit_breaker_tripped: boolean;
    circuit_breaker_reason: string;
    window_index: number;
    next_window_at: string;
    pacing_grid_sec: number;
    min_probe_gap_sec: number;
    auth_status?: string;
    max_active_sessions?: number;
    reserved_slots?: number;
  };
  autodl: {
    channel: string;
    configured: boolean;
    available_yuan: number;
    assets_milli_yuan: number;
    blocked_milli_yuan: number;
    voucher_yuan: number;
    active_instances: number;
  };
  tailscale: {
    channel: string;
    configured: boolean;
    tailnet: string;
    online_gpu_devices: number;
  };
}

export interface Keepalive {
  enabled: boolean;
  state: string;
  last_ls_at: string;
  last_exec_at: string;
  ls_ok_count: number;
  exec_ok_count: number;
  consecutive_failures: number;
  lost_streak: number;
  last_error: string;
}

export interface NodeTailscale {
  enabled: boolean;
  ip: string;
  hostname: string;
  device_id: string;
  online: boolean;
  mode: string;
  relay: string;
  last_seen_at: string;
}

export interface FleetNode {
  id: string;
  name: string;
  provider: Provider;
  provider_id: string;
  slot_id: string;
  role: string;
  status: NodeStatus;
  gpu_model: string;
  gpu_count: number;
  vram_gb: number;
  region: string;
  machine_shape: string;
  cost_per_hour: number;
  currency: string;
  ssh_command: string;
  jupyter_url: string;
  keepalive: Keepalive;
  tailscale: NodeTailscale;
  lifecycle_step: LifecycleStep | string;
  created_at: string;
  /** 契约未定义；后端若返回则在检视器中按住显示。 */
  root_password?: string;
}

export interface ProvisionRequest {
  provider: Provider;
  name: string;
  role: string;
  gpu_spec: string;
  region: string;
  image_uuid: string;
  max_price_yuan_per_hr: number;
  high_mem: boolean;
  join_tailscale: boolean;
  tailscale_tags: string[];
  bootstrap_cmd: string;
}

export interface ProvisionResponse {
  ok: boolean;
  node: FleetNode;
  bootstrap_script: string;
}

export interface ActionResponse {
  ok: boolean;
  action: NodeAction;
  node: FleetNode;
  steps: string[];
}

export interface StockItem {
  region: string;
  gpu_model: string;
  spec_uuid_hint: string;
  idle_gpus: number;
  total_gpus: number;
  chip_corp: string;
  cpu_arch: string;
  checked_at: string;
}

export interface ColabProbe {
  gpu: string;
  high_mem: boolean;
  last_probe_at: string;
  last_outcome: string;
  elapsed_ms: number;
}

export interface StockResponse {
  checked_at: string;
  autodl_stock: StockItem[];
  colab_probes: ColabProbe[];
}

export interface Candidate {
  provider: Provider;
  gpu: string;
  high_mem?: boolean;
  region?: string;
  max_price_yuan?: number;
}

export interface Slot {
  id: string;
  role: string;
  target_count: number;
  /** 数字越大越先评估 */
  priority?: number;
  /** 为高优槽位预留 Colab 并发名额 */
  reserve_colab_quota?: boolean;
  candidates: Candidate[];
  join_tailscale: boolean;
  keepalive_enabled: boolean;
  assigned_node_ids: string[];
  state: string;
  last_attempt_at: string;
  last_error: string;
}

export interface ReconcileResponse {
  ok: boolean;
  reconciled_at: string;
  actions: string[];
}

export interface TailscaleDevice {
  id: string;
  hostname: string;
  name: string;
  ip: string;
  tags: string[];
  ephemeral: boolean;
  online: boolean;
  last_seen: string;
  client_version: string;
}

export interface BootstrapPreviewRequest {
  hostname: string;
  provider: Provider;
  tags: string[];
  socks5_port: number;
  http_proxy_port: number;
}

export interface BootstrapPreview {
  shell_script: string;
  colab_python: string;
}

export interface FleetEvent {
  id: number;
  ts: string;
  kind: string;
  provider: Provider | "tailscale" | "fleet" | string;
  node_id: string;
  slot_id: string;
  level: EventLevel | string;
  message: string;
  detail: string;
}

// ---------------------------------------------------------------- 登录与凭据（契约增量）

export interface AuthUser {
  email: string;
  role: string;
}

export interface AuthSession {
  authenticated: boolean;
  auth_required: boolean;
  session_expired: boolean;
  expired_email: string;
  user: AuthUser | null;
  expires_at: string;
  resend_configured: boolean;
  demo_mode: boolean;
  /** 本次请求的鉴权方式（新后端才返回）。 */
  auth_method?: "session" | "api_key" | "none" | string;
  scope?: ApiKeyScope;
  key_id?: string;
}

export interface SendCodeResponse {
  ok: boolean;
  expires_in_sec: number;
  cooldown_sec: number;
  demo_code?: string;
}

export interface VerifyCodeResponse {
  ok: boolean;
  user: AuthUser;
  expires_at: string;
}

export type ColabAuthStatus = "ok" | "expired" | "awaiting_code" | "unconfigured" | "error";
export type KeyStatus = "ok" | "unconfigured" | "invalid";

export interface ProvidersAuth {
  colab: { status: ColabAuthStatus | string; auth_mode: string; auth_url: string; message: string };
  autodl: { status: KeyStatus | string; configured: boolean; available_yuan: number };
  tailscale: { status: KeyStatus | string; configured: boolean; tailnet: string };
}

export interface ColabAuthStart {
  ok: boolean;
  status: string;
  auth_url: string;
}

// ---------------------------------------------------------------- Agent API Keys（契约 2.13）

export type ApiKeyScope = "full" | "read" | string;

export interface ApiKeyItem {
  id: string;
  name: string;
  /** 只有前若干位，如 gpf_9f3c1e2a... */
  prefix: string;
  scope: ApiKeyScope;
  /** managed = 持久化签发，可吊销；env = 环境变量静态 Key，不可通过 API 吊销 */
  source: "managed" | "env" | string;
  created_by: string;
  created_at: string;
  /** 空串 = 永不过期 */
  expires_at: string;
  /** 空串 = 从未使用 */
  last_used_at: string;
}

export interface CreateApiKeyRequest {
  name: string;
  scope?: ApiKeyScope;
  /** 0 = 永不过期 */
  ttl_days?: number;
}

export interface CreateApiKeyResponse {
  ok: boolean;
  /** 明文只在签发时返回这一次 */
  token: string;
  key: ApiKeyItem;
}

export interface CredentialsUpdate {
  autodl_token?: string;
  tailscale_client_id?: string;
  tailscale_client_secret?: string;
  tailscale_tailnet?: string;
}

/** 界面只认这个接口；live.ts 走真实 HTTP/SSE，sim.ts 在浏览器内模拟同一套行为。 */
export interface FleetApi {
  readonly kind: "live" | "sim";
  health(): Promise<Health>;
  overview(): Promise<Overview>;
  nodes(): Promise<FleetNode[]>;
  provision(req: ProvisionRequest): Promise<ProvisionResponse>;
  action(id: string, action: NodeAction): Promise<ActionResponse>;
  stock(regions?: string[]): Promise<StockResponse>;
  slots(): Promise<Slot[]>;
  putSlots(slots: Slot[]): Promise<Slot[]>;
  reconcile(): Promise<ReconcileResponse>;
  devices(): Promise<TailscaleDevice[]>;
  bootstrapPreview(req: BootstrapPreviewRequest): Promise<BootstrapPreview>;
  recentEvents(): Promise<FleetEvent[]>;
  /** 订阅实时事件；返回取消函数。onStatus 报告连接状态。 */
  subscribe(onEvent: (e: FleetEvent) => void, onStatus?: (s: StreamStatus) => void): () => void;
  authSession(): Promise<AuthSession>;
  sendCode(email: string): Promise<SendCodeResponse>;
  verifyCode(email: string, code: string): Promise<VerifyCodeResponse>;
  logout(): Promise<void>;
  providersAuth(): Promise<ProvidersAuth>;
  colabAuthStart(force: boolean): Promise<ColabAuthStart>;
  colabAuthComplete(code: string): Promise<{ ok: boolean; balance_cu: number }>;
  putCredentials(c: CredentialsUpdate): Promise<void>;
  apiKeys(): Promise<ApiKeyItem[]>;
  createApiKey(req: CreateApiKeyRequest): Promise<CreateApiKeyResponse>;
  revokeApiKey(id: string): Promise<void>;
  /** 释放模拟器计时器等资源。 */
  dispose?(): void;
}

export type StreamStatus = "connecting" | "open" | "retrying" | "closed";
