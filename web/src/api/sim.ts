// 浏览器内模拟器：实现与真实后端相同的 FleetApi，状态会随时间与操作真实推进。
// 只在 ?demo=1 或后端不可达时启用；不发任何网络请求。示例数据中的 IP 只用 tailnet 100.x 段，
// 凭据一律是明显的占位符。
import { failAuth } from "./auth";
import type {
  ActionResponse, ApiKeyItem, AuthSession, AuthUser, BootstrapPreview, BootstrapPreviewRequest, Candidate, ColabAuthStart, ColabProbe,
  CreateApiKeyRequest, CreateApiKeyResponse, CredentialsUpdate, FleetApi, FleetEvent, FleetNode, Health, NodeAction, Overview, ProvidersAuth, ProvisionRequest,
  ProvisionResponse, ReconcileResponse, SendCodeResponse, Slot, StockItem, StockResponse, StreamStatus, TailscaleDevice,
  VerifyCodeResponse,
} from "./types";

const SEC = 1000;
const MIN = 60 * SEC;
const iso = (t: number) => new Date(t).toISOString();
const clone = <T,>(v: T): T => structuredClone(v);
const rnd = (a: number, b: number) => a + Math.random() * (b - a);
const pick = <T,>(xs: T[]) => xs[Math.floor(Math.random() * xs.length)];
const hex = (n: number) => Array.from({ length: n }, () => Math.floor(Math.random() * 16).toString(16)).join("");
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

export const SIM_REGIONS = ["westDC2", "westDC3", "beijingDC2", "neimengDC1", "foshanDC1"];

/** 库存展示名（gpu_name_set）与容器实例 Pro 规格号（gpu_spec_uuid）的对照，仅模拟数据使用。 */
export const SIM_GPU_TABLE: { name: string; spec: string; vram: number; price: number; base: number }[] = [
  { name: "RTX 4090", spec: "v-48g", vram: 48, price: 2.48, base: 512 },
  { name: "RTX 4090D", spec: "4090D", vram: 24, price: 1.88, base: 384 },
  { name: "RTX 5090", spec: "5090-p", vram: 32, price: 3.18, base: 256 },
  { name: "RTX PRO 6000", spec: "pro6000-p", vram: 96, price: 5.98, base: 96 },
  { name: "H800", spec: "h800", vram: 80, price: 11.5, base: 64 },
];
const specInfo = (spec: string) => SIM_GPU_TABLE.find((g) => g.spec === spec);

const COLAB_GPU: Record<string, { model: string; vram: number; cu: number }> = {
  T4: { model: "NVIDIA T4", vram: 15, cu: 1.84 },
  L4: { model: "NVIDIA L4", vram: 22, cu: 2.73 },
  G4: { model: "NVIDIA RTX PRO 6000 (G4)", vram: 96, cu: 7.1 },
  A100: { model: "NVIDIA A100", vram: 40, cu: 11.77 },
  H100: { model: "NVIDIA H100", vram: 80, cu: 18.2 },
};

interface Probe {
  at: number;
  cand: Candidate;
  slotId: string;
}

type EvIn = Partial<FleetEvent> & Pick<FleetEvent, "kind" | "message">;

export class SimFleet implements FleetApi {
  readonly kind = "sim" as const;
  private started = Date.now();
  private fleet: FleetNode[] = [];
  private slotList: Slot[] = [];
  private stockItems: StockItem[] = [];
  private stockAt = Date.now();
  private probes: ColabProbe[] = [];
  private events: FleetEvent[] = [];
  private seq = 1000;
  private listeners = new Set<(e: FleetEvent) => void>();
  private timer: ReturnType<typeof setInterval> | undefined;
  private timeouts = new Set<ReturnType<typeof setTimeout>>();
  private probeQueue: Probe[] = [];
  private colab = {
    balance: 2006.72,
    breaker: false,
    reason: "",
    windowIndex: 14,
    nextWindowAt: Date.now() + 47 * SEC,
  };
  private autodl = { assets: 250000, blocked: 1500, voucher: 20 };
  private ambientAt = Date.now() + 4 * SEC;
  private devicesGone = new Set<string>();
  // 登录：模拟开启认证，初始已登录，会话 47 分钟后到期
  private auth = {
    user: { email: "operator@example.com", role: "admin" } as AuthUser | null,
    expiresAt: Date.now() + 47 * MIN,
    expired: false,
    expiredEmail: "",
    codes: new Map<string, { code: string; until: number; sentAt: number }>(),
  };
  private prov: ProvidersAuth = {
    colab: { status: "ok", auth_mode: "oauth2", auth_url: "", message: "" },
    autodl: { status: "ok", configured: true, available_yuan: 0 },
    tailscale: { status: "ok", configured: true, tailnet: "-" },
  };

  private guard(): void {
    if (this.auth.expired || !this.auth.user) {
      throw failAuth({ session_expired: this.auth.expired, code: this.auth.expired ? "session_expired" : "unauthenticated", expired_email: this.auth.expiredEmail, error: "authentication required" });
    }
    if (Date.now() > this.auth.expiresAt) {
      this.expireSession();
      this.guard();
    }
  }
  // Agent API Keys：一把环境变量静态 Key（不可吊销）+ 一把托管 Key；只保存元数据，明文签发后即丢弃
  private keys: ApiKeyItem[] = [
    {
      id: "env_" + hex(12), name: "ci-watcher", prefix: "ci_ro_static...", scope: "read", source: "env", created_by: "",
      created_at: "", expires_at: "", last_used_at: iso(Date.now() - 3 * MIN),
    },
    {
      id: "key_" + hex(12), name: "claude-code", prefix: "gpf_" + hex(8) + "...", scope: "full", source: "managed", created_by: "operator@example.com",
      created_at: iso(Date.now() - 2 * 24 * 60 * MIN), expires_at: iso(Date.now() + 88 * 24 * 60 * MIN), last_used_at: iso(Date.now() - 41 * SEC),
    },
  ];

  private colabOk() {
    return this.prov.colab.status === "ok";
  }

  constructor() {
    this.seed();
    this.timer = setInterval(() => this.tick(), SEC);
  }

  dispose() {
    clearInterval(this.timer);
    this.timeouts.forEach((t) => clearTimeout(t));
    this.listeners.clear();
  }

  private later(fn: () => void, ms: number) {
    const t = setTimeout(() => {
      this.timeouts.delete(t);
      fn();
    }, ms);
    this.timeouts.add(t);
  }

  // ---------------------------------------------------------------- 初始状态
  private colabNode(name: string, gpu: string, slot: string, role: string, ip: string, lsAgo: number, execAgo: number, ageMin: number, relay: string): FleetNode {
    const now = Date.now();
    return {
      id: "colab:" + name,
      name,
      provider: "colab",
      provider_id: "gpu-" + gpu.toLowerCase() + "-s-" + hex(10) + "-example",
      slot_id: slot,
      role,
      status: "running",
      gpu_model: COLAB_GPU[gpu].model,
      gpu_count: 1,
      vram_gb: COLAB_GPU[gpu].vram,
      region: "colab-managed",
      machine_shape: "Standard",
      cost_per_hour: COLAB_GPU[gpu].cu,
      currency: "CU",
      ssh_command: "",
      jupyter_url: "",
      keepalive: {
        enabled: true, state: "OK", last_ls_at: iso(now - lsAgo), last_exec_at: iso(now - execAgo),
        ls_ok_count: Math.round(ageMin / 3), exec_ok_count: Math.round(ageMin / 15), consecutive_failures: 0, lost_streak: 0, last_error: "",
      },
      tailscale: {
        enabled: true, ip, hostname: "gpufleet-" + name, device_id: "dev-" + hex(6), online: true, mode: "userspace",
        relay, last_seen_at: iso(now - 9 * SEC),
      },
      lifecycle_step: "",
      created_at: iso(now - ageMin * MIN),
    };
  }

  private seed() {
    const now = Date.now();
    const ad = this.autodlNode("xq-burst-4090", "v-48g", "westDC2", "slot-actor", "actor", 37, "100.80.31.9");
    this.fleet = [
      this.colabNode("hub-xq-l4-2", "L4", "slot-evaluator", "evaluator", "100.80.12.34", 2 * MIN + 41 * SEC, 13 * MIN + 30 * SEC, 148, "derp-gz"),
      this.colabNode("hub-xq-t4-1", "T4", "slot-actor", "actor", "100.80.12.71", 52 * SEC, 6 * MIN, 61, "derp-hkg"),
      ad,
    ];
    this.slotList = [
      {
        id: "slot-learner", role: "learner", target_count: 1, priority: 100, reserve_colab_quota: true,
        candidates: [
          { provider: "colab", gpu: "G4", high_mem: false },
          { provider: "colab", gpu: "A100", high_mem: true },
          { provider: "colab", gpu: "H100", high_mem: false },
          { provider: "autodl", gpu: "v-48g", region: "westDC2", max_price_yuan: 2.8 },
        ],
        join_tailscale: true, keepalive_enabled: true, assigned_node_ids: [], state: "hunting",
        last_attempt_at: iso(now - 14 * MIN + 13 * SEC), last_error: "Colab pools returned 503; waiting next window",
      },
      {
        id: "slot-evaluator", role: "evaluator", target_count: 1, priority: 50, reserve_colab_quota: false,
        candidates: [
          { provider: "colab", gpu: "L4", high_mem: false },
          { provider: "colab", gpu: "G4", high_mem: false },
          { provider: "autodl", gpu: "4090D", region: "beijingDC2", max_price_yuan: 1.98 },
        ],
        join_tailscale: true, keepalive_enabled: true, assigned_node_ids: ["colab:hub-xq-l4-2"], state: "satisfied",
        last_attempt_at: iso(now - 148 * MIN), last_error: "",
      },
      {
        id: "slot-actor", role: "actor", target_count: 2, priority: 10, reserve_colab_quota: false,
        candidates: [
          { provider: "colab", gpu: "T4", high_mem: false },
          { provider: "autodl", gpu: "v-48g", region: "westDC2", max_price_yuan: 2.8 },
          { provider: "autodl", gpu: "4090D", region: "westDC3", max_price_yuan: 2.2 },
        ],
        join_tailscale: true, keepalive_enabled: true, assigned_node_ids: ["colab:hub-xq-t4-1", ad.id], state: "satisfied",
        last_attempt_at: iso(now - 37 * MIN), last_error: "",
      },
    ];
    this.refreshStock(true);
    this.probes = [
      { gpu: "G4", high_mem: false, last_probe_at: iso(now - 14 * MIN + 13 * SEC), last_outcome: "503 Service Unavailable", elapsed_ms: 31200 },
      { gpu: "A100", high_mem: true, last_probe_at: iso(now - 13 * MIN + 30 * SEC), last_outcome: "503 Service Unavailable", elapsed_ms: 30480 },
      { gpu: "H100", high_mem: false, last_probe_at: iso(now - 12 * MIN + 46 * SEC), last_outcome: "503 Service Unavailable", elapsed_ms: 32010 },
      { gpu: "L4", high_mem: false, last_probe_at: iso(now - 148 * MIN), last_outcome: "200 assigned", elapsed_ms: 18400 },
      { gpu: "T4", high_mem: false, last_probe_at: iso(now - 61 * MIN), last_outcome: "200 assigned", elapsed_ms: 9800 },
    ];
    const back: Omit<FleetEvent, "id">[] = [];
    const add = (ago: number, e: EvIn) => back.push({ ts: iso(now - ago), provider: "fleet", node_id: "", slot_id: "", level: "info", detail: "", ...e });
    add(31 * MIN, { kind: "reconcile", message: "reconcile tick: 3 slots, 2 satisfied, 1 hunting", detail: "trigger=timer" });
    add(29 * MIN, { kind: "window_open", provider: "colab", message: "colab window #13 opened", detail: "grid=900s gap>=12s" });
    add(28 * MIN + 30 * SEC, { kind: "probe_503", provider: "colab", slot_id: "slot-learner", level: "warn", message: "colab new --gpu G4 → 503 Service Unavailable", detail: "elapsed=30.9s COLAB_CLI_ASSIGN_RETRIES=0" });
    add(27 * MIN + 46 * SEC, { kind: "probe_503", provider: "colab", slot_id: "slot-learner", level: "warn", message: "colab new --gpu A100 --high-mem → 503 Service Unavailable", detail: "elapsed=31.6s" });
    add(26 * MIN + 2 * SEC, { kind: "orphan_session", provider: "colab", level: "warn", message: "colab sessions: [?] gpu-t4-s-7f3a91-orphan has no local record", detail: "not adopted, not stopped — inspect manually" });
    add(24 * MIN, { kind: "stock_refresh", provider: "autodl", message: "gpu_stock scanned 5 regions", detail: "westDC2 RTX 4090 idle=42/512" });
    add(21 * MIN, { kind: "keepalive_ok", provider: "colab", node_id: "colab:hub-xq-l4-2", slot_id: "slot-evaluator", message: "colab ls heartbeat OK", detail: "channel=ls" });
    add(18 * MIN, { kind: "tailscale_seen", provider: "tailscale", message: "tailnet: 3/3 gpufleet devices online", detail: "derp-gz, derp-hkg, direct" });
    add(15 * MIN, { kind: "window_open", provider: "colab", message: "colab window #14 opened", detail: "grid=900s gap>=12s" });
    add(14 * MIN - 13 * SEC, { kind: "probe_503", provider: "colab", slot_id: "slot-learner", level: "warn", message: "colab new --gpu G4 → 503 Service Unavailable", detail: "elapsed=31.2s COLAB_CLI_ASSIGN_RETRIES=0" });
    add(13 * MIN - 30 * SEC, { kind: "probe_503", provider: "colab", slot_id: "slot-learner", level: "warn", message: "colab new --gpu A100 --high-mem → 503 Service Unavailable", detail: "elapsed=30.5s" });
    add(12 * MIN - 46 * SEC, { kind: "probe_503", provider: "colab", slot_id: "slot-learner", level: "warn", message: "colab new --gpu H100 → 503 Service Unavailable", detail: "elapsed=32.0s; waiting next window" });
    add(9 * MIN, { kind: "keepalive_ok", provider: "colab", node_id: "colab:hub-xq-t4-1", slot_id: "slot-actor", message: "colab exec heartbeat OK", detail: "channel=exec" });
    add(5 * MIN, { kind: "autodl_status", provider: "autodl", node_id: ad.id, slot_id: "slot-actor", message: "instance/pro/status → running", detail: "GET ?instance_uuid=" + ad.provider_id });
    add(2 * MIN, { kind: "burn_rate", provider: "fleet", message: "burn ¥2.48/hr · 4.57 CU/hr", detail: "autodl=1 colab=2" });
    back.forEach((e) => this.events.push({ ...e, id: ++this.seq }));
  }

  private autodlNode(name: string, spec: string, region: string, slot: string, role: string, ageMin: number, ip: string): FleetNode {
    const g = specInfo(spec);
    const uuid = "pro-" + hex(12);
    const now = Date.now();
    const port = 30000 + Math.floor(Math.random() * 20000);
    return {
      id: "autodl:" + uuid,
      name,
      provider: "autodl",
      provider_id: uuid,
      slot_id: slot,
      role,
      status: "running",
      gpu_model: g?.name ?? spec,
      gpu_count: 1,
      vram_gb: g?.vram ?? 24,
      region,
      machine_shape: spec + " × 1",
      cost_per_hour: g?.price ?? 2,
      currency: "CNY",
      ssh_command: "ssh -p " + port + " root@" + region.toLowerCase() + ".autodl.example",
      jupyter_url: "https://" + uuid + ".jupyter.autodl.example/lab",
      root_password: "demo-pw-not-real",
      keepalive: {
        enabled: false, state: "N/A", last_ls_at: "", last_exec_at: "", ls_ok_count: 0, exec_ok_count: 0,
        consecutive_failures: 0, lost_streak: 0, last_error: "",
      },
      tailscale: {
        enabled: true, ip, hostname: "gpufleet-" + name, device_id: ip ? "dev-" + hex(6) : "", online: !!ip, mode: "userspace",
        relay: ip ? "direct" : "", last_seen_at: ip ? iso(now - 4 * SEC) : "",
      },
      lifecycle_step: "",
      created_at: iso(now - ageMin * MIN),
    };
  }

  private refreshStock(initial = false) {
    const now = Date.now();
    const prev = new Map(this.stockItems.map((s) => [s.region + s.gpu_model, s]));
    const items: StockItem[] = [];
    SIM_REGIONS.forEach((region, ri) => {
      SIM_GPU_TABLE.forEach((g, gi) => {
        if ((ri + gi) % 4 === 3 && g.spec !== "v-48g") return; // 不是每个区都有每种卡
        const total = Math.round(g.base * [1, 0.6, 0.8, 1.4, 0.5][ri]);
        const old = prev.get(region + g.name);
        let idle: number;
        if (initial || !old) {
          const ratio = [0.08, 0.02, 0.15, 0.0, 0.3][(ri * 3 + gi) % 5];
          idle = region === "westDC2" && g.spec === "v-48g" ? 42 : Math.round(total * ratio);
        } else {
          idle = Math.max(0, Math.min(total, old.idle_gpus + Math.round(rnd(-3, 3.4))));
        }
        items.push({ region, gpu_model: g.name, spec_uuid_hint: g.spec, idle_gpus: idle, total_gpus: total, chip_corp: "nvidia", cpu_arch: "x86", checked_at: iso(now) });
      });
    });
    this.stockItems = items;
    this.stockAt = now;
  }

  // ---------------------------------------------------------------- 事件
  private emit(e: EvIn) {
    const ev: FleetEvent = { id: ++this.seq, ts: iso(Date.now()), provider: "fleet", node_id: "", slot_id: "", level: "info", detail: "", ...e };
    this.events.push(ev);
    if (this.events.length > 500) this.events.splice(0, this.events.length - 500);
    if (this.auth.expired || !this.auth.user) return; // 会话失效时 SSE 已断开，事件只进 recent 缓冲
    this.listeners.forEach((f) => f(clone(ev)));
  }

  // ---------------------------------------------------------------- 时钟
  private tick() {
    const now = Date.now();
    for (const n of this.fleet) {
      if (n.status !== "running" && n.status !== "degraded") continue;
      if (n.provider === "autodl") this.autodl.assets -= (n.cost_per_hour * 1000) / 3600; // 毫元
      else this.colab.balance -= n.cost_per_hour / 3600;
    }
    for (const n of this.fleet) {
      if (n.provider !== "colab" || !n.keepalive.enabled || n.status !== "running" || !this.colabOk()) continue;
      const k = n.keepalive;
      if (now - Date.parse(k.last_ls_at) >= 3 * MIN) this.heartbeat(n, "ls");
      if (now - Date.parse(k.last_exec_at) >= 15 * MIN) this.heartbeat(n, "exec");
    }
    if (now >= this.colab.nextWindowAt) {
      this.colab.windowIndex += 1;
      while (this.colab.nextWindowAt <= now) this.colab.nextWindowAt += 15 * MIN;
      this.openWindow();
    }
    while (this.probeQueue.length && this.probeQueue[0].at <= now) this.runProbe(this.probeQueue.shift()!);
    if (now >= this.ambientAt) {
      this.ambientAt = now + rnd(9, 16) * SEC;
      this.ambient();
    }
    if (now - this.stockAt > 60 * SEC) {
      this.refreshStock();
      const w = this.stockItems.find((s) => s.region === "westDC2" && s.spec_uuid_hint === "v-48g");
      this.emit({ kind: "stock_refresh", provider: "autodl", message: "gpu_stock scanned " + SIM_REGIONS.length + " regions", detail: w ? "westDC2 RTX 4090 idle=" + w.idle_gpus + "/" + w.total_gpus : "" });
    }
    this.updateSlotStates();
  }

  private heartbeat(n: FleetNode, ch: "ls" | "exec", manual = false) {
    const now = iso(Date.now());
    const fail = !manual && Math.random() < 0.04;
    if (ch === "ls") n.keepalive.last_ls_at = now;
    else n.keepalive.last_exec_at = now;
    if (fail) {
      n.keepalive.consecutive_failures += 1;
      n.keepalive.last_error = ch === "ls" ? "colab ls: read timeout after 20s" : "colab exec: websocket closed (1006)";
      n.keepalive.state = "RETRY";
      this.emit({ kind: "keepalive_fail", provider: "colab", node_id: n.id, slot_id: n.slot_id, level: "warn", message: "colab " + ch + " heartbeat failed (" + n.keepalive.consecutive_failures + ")", detail: n.keepalive.last_error });
      return;
    }
    if (ch === "ls") n.keepalive.ls_ok_count += 1;
    else n.keepalive.exec_ok_count += 1;
    n.keepalive.consecutive_failures = 0;
    n.keepalive.state = "OK";
    n.keepalive.last_error = "";
    this.emit({
      kind: "keepalive_ok", provider: "colab", node_id: n.id, slot_id: n.slot_id,
      message: "colab " + ch + " heartbeat OK" + (manual ? " (manual ping)" : ""), detail: "ls_ok=" + n.keepalive.ls_ok_count + " exec_ok=" + n.keepalive.exec_ok_count,
    });
  }

  private openWindow() {
    this.emit({ kind: "window_open", provider: "colab", message: "colab window #" + this.colab.windowIndex + " opened", detail: "grid=900s gap>=12s" });
    if (!this.colabOk()) {
      this.emit({ kind: "probe_skipped", provider: "colab", level: "warn", message: "colab oauth " + this.prov.colab.status + " — window skipped", detail: "re-authorize via /providers/colab/auth/start" });
      return;
    }
    if (this.colab.breaker) {
      this.emit({ kind: "probe_skipped", provider: "colab", level: "warn", message: "circuit breaker tripped — window skipped, no colab new issued", detail: this.colab.reason });
      return;
    }
    let at = Date.now() + 2 * SEC;
    for (const s of this.slotList) {
      if (s.assigned_node_ids.length >= s.target_count) continue;
      for (const c of s.candidates) {
        if (c.provider !== "colab") continue;
        this.probeQueue.push({ at, cand: c, slotId: s.id });
        at += 12 * SEC;
      }
    }
    if (this.probeQueue.length === 0) this.emit({ kind: "window_idle", provider: "colab", message: "no hunting slot needs colab this window" });
    if (this.colab.windowIndex % 3 === 0) {
      this.emit({ kind: "orphan_session", provider: "colab", level: "warn", message: "colab sessions: [?] gpu-t4-s-7f3a91-orphan has no local record", detail: "not adopted, not stopped — inspect manually" });
    }
  }

  private runProbe(p: Probe) {
    if (this.colab.breaker) return;
    const slot = this.slotList.find((s) => s.id === p.slotId);
    if (!slot || slot.assigned_node_ids.length >= slot.target_count) return;
    const cmd = "colab new --gpu " + p.cand.gpu + (p.cand.high_mem ? " --high-mem" : "");
    const elapsed = Math.round(rnd(28500, 33500));
    const ok = Math.random() < 0.18;
    const outcome = ok ? "200 assigned" : "503 Service Unavailable";
    const rec: ColabProbe = { gpu: p.cand.gpu, high_mem: !!p.cand.high_mem, last_probe_at: iso(Date.now()), last_outcome: outcome, elapsed_ms: ok ? Math.round(elapsed / 2) : elapsed };
    const probe = this.probes.find((x) => x.gpu === rec.gpu && x.high_mem === rec.high_mem);
    if (probe) Object.assign(probe, rec);
    else this.probes.push(rec);
    slot.last_attempt_at = rec.last_probe_at;
    if (!ok) {
      slot.last_error = "Colab pools returned 503; waiting next window";
      this.emit({ kind: "probe_503", provider: "colab", slot_id: slot.id, level: "warn", message: cmd + " → 503 Service Unavailable", detail: "elapsed=" + (elapsed / 1000).toFixed(1) + "s COLAB_CLI_ASSIGN_RETRIES=0" });
      return;
    }
    this.probeQueue = this.probeQueue.filter((q) => q.slotId !== slot.id);
    const name = "hub-" + slot.role.slice(0, 5) + "-" + p.cand.gpu.toLowerCase() + "-" + hex(2);
    const node = this.colabNode(name, COLAB_GPU[p.cand.gpu] ? p.cand.gpu : "T4", slot.id, slot.role, "", 0, 0, 0, "");
    node.status = "starting";
    node.machine_shape = p.cand.high_mem ? "High-RAM" : "Standard";
    node.keepalive.enabled = slot.keepalive_enabled;
    node.keepalive.state = "PENDING";
    node.tailscale = { enabled: slot.join_tailscale, ip: "", hostname: "gpufleet-" + name, device_id: "", online: false, mode: "userspace", relay: "", last_seen_at: "" };
    this.fleet.push(node);
    slot.assigned_node_ids.push(node.id);
    slot.last_error = "";
    this.emit({ kind: "probe_ok", provider: "colab", node_id: node.id, slot_id: slot.id, message: cmd + " → assigned " + node.provider_id, detail: "elapsed=" + (rec.elapsed_ms / 1000).toFixed(1) + "s" });
    this.bootNode(node, 5 * SEC);
  }

  private bootNode(node: FleetNode, delay: number) {
    this.later(() => {
      if (!this.fleet.includes(node) || node.status !== "starting") return;
      node.status = "running";
      if (node.provider === "colab") {
        node.keepalive.state = "OK";
        node.keepalive.last_ls_at = iso(Date.now());
        node.keepalive.last_exec_at = iso(Date.now());
      }
      this.emit({ kind: "node_status", provider: node.provider, node_id: node.id, slot_id: node.slot_id, message: node.name + " → running", detail: node.provider === "autodl" ? "create auto-powers-on; power_on not called" : "kernel IDLE" });
      if (node.tailscale.enabled) this.later(() => this.joinTailnet(node), 4 * SEC);
    }, delay);
  }

  private joinTailnet(node: FleetNode) {
    if (!this.fleet.includes(node) || node.status === "shutdown") return;
    node.tailscale.ip = node.tailscale.ip || "100.80." + Math.floor(rnd(32, 250)) + "." + Math.floor(rnd(2, 250));
    node.tailscale.device_id = node.tailscale.device_id || "dev-" + hex(6);
    node.tailscale.online = true;
    node.tailscale.relay = pick(["derp-gz", "derp-hkg", "direct"]);
    node.tailscale.last_seen_at = iso(Date.now());
    this.devicesGone.delete(node.id);
    this.emit({ kind: "tailscale_join", provider: "tailscale", node_id: node.id, slot_id: node.slot_id, message: node.tailscale.hostname + " joined tailnet as " + node.tailscale.ip, detail: "--tun=userspace-networking socks5=:1055 http=:1056 relay=" + node.tailscale.relay });
  }

  private ambient() {
    const live = this.fleet.filter((n) => n.tailscale.online);
    if (live.length && Math.random() < 0.6) {
      const n = pick(live);
      n.tailscale.last_seen_at = iso(Date.now());
      this.emit({ kind: "tailscale_seen", provider: "tailscale", node_id: n.id, slot_id: n.slot_id, level: "debug", message: n.tailscale.hostname + " last_seen refreshed", detail: "relay=" + (n.tailscale.relay || "direct") });
      return;
    }
    const ad = this.fleet.find((n) => n.provider === "autodl" && n.status === "running");
    if (ad) this.emit({ kind: "autodl_status", provider: "autodl", node_id: ad.id, slot_id: ad.slot_id, level: "debug", message: "instance/pro/status → running", detail: "GET ?instance_uuid=" + ad.provider_id });
  }

  private updateSlotStates() {
    const alive = new Set(this.fleet.filter((n) => n.lifecycle_step !== "released" && n.status !== "lost").map((n) => n.id));
    for (const s of this.slotList) {
      s.assigned_node_ids = s.assigned_node_ids.filter((id) => alive.has(id));
      const n = s.assigned_node_ids.length;
      s.state = n >= s.target_count ? "satisfied" : this.colab.breaker && s.candidates.every((c) => c.provider === "colab") ? "blocked" : "hunting";
    }
  }

  // ---------------------------------------------------------------- 接口实现
  async health(): Promise<Health> {
    return { ok: true, version: "0.1.0-sim", uptime_sec: Math.round((Date.now() - this.started) / 1000), demo_mode: true };
  }

  async overview(): Promise<Overview> {
    this.guard();
    const running = this.fleet.filter((n) => n.status === "running" || n.status === "degraded");
    const cny = running.filter((n) => n.provider === "autodl").reduce((a, n) => a + n.cost_per_hour, 0);
    const cu = running.filter((n) => n.provider === "colab").reduce((a, n) => a + n.cost_per_hour, 0);
    const assets = Math.round(this.autodl.assets);
    return {
      updated_at: iso(Date.now()),
      demo_mode: true,
      burn_rate: { cny_per_hour: round2(cny), colab_cu_per_hour: round2(cu) },
      counts: {
        online_nodes: running.length,
        total_nodes: this.fleet.length,
        desired_slots: this.slotList.length,
        satisfied_slots: this.slotList.filter((s) => s.assigned_node_ids.length >= s.target_count).length,
        healthy_keepalives: this.fleet.filter((n) => n.keepalive.enabled && n.keepalive.state === "OK").length,
        tailnet_online: this.fleet.filter((n) => n.tailscale.online).length,
        total_vram_gb: running.reduce((a, n) => a + n.vram_gb * n.gpu_count, 0),
      },
      colab: {
        channel: "colab-cli", configured: true, balance_cu: round2(this.colab.balance), rate_cu_per_hr: round2(cu),
        active_assignments: this.fleet.filter((n) => n.provider === "colab" && n.status !== "shutdown" && n.status !== "lost").length,
        circuit_breaker_tripped: this.colab.breaker, circuit_breaker_reason: this.colab.reason,
        window_index: this.colab.windowIndex, next_window_at: iso(this.colab.nextWindowAt), pacing_grid_sec: 900, min_probe_gap_sec: 12,
        auth_status: this.prov.colab.status, max_active_sessions: 3,
        reserved_slots: this.slotList.filter((s) => s.reserve_colab_quota && s.candidates.some((c) => c.provider === "colab")).length,
      },
      autodl: {
        channel: "openapi", configured: true, available_yuan: (assets - this.autodl.blocked) / 1000,
        assets_milli_yuan: assets, blocked_milli_yuan: this.autodl.blocked, voucher_yuan: this.autodl.voucher,
        active_instances: this.fleet.filter((n) => n.provider === "autodl" && n.lifecycle_step !== "released").length,
      },
      tailscale: { channel: "oauth-v2+userspace", configured: true, tailnet: "-", online_gpu_devices: this.fleet.filter((n) => n.tailscale.online).length },
    };
  }

  async nodes(): Promise<FleetNode[]> {
    this.guard();
    return clone(this.fleet);
  }

  async provision(req: ProvisionRequest): Promise<ProvisionResponse> {
    this.guard();
    await sleep(600);
    if (!req.name.trim()) throw new Error("400 name is required");
    if (this.fleet.some((n) => n.name === req.name)) throw new Error("409 name " + req.name + " already in use");
    let node: FleetNode;
    if (req.provider === "autodl") {
      const g = specInfo(req.gpu_spec);
      if (!g) throw new Error('400 unknown gpu_spec_uuid "' + req.gpu_spec + '" (库存展示名不能当规格号用)');
      const st = this.stockItems.find((s) => s.region === req.region && s.spec_uuid_hint === req.gpu_spec);
      if (!st || st.idle_gpus === 0) throw new Error("409 no idle " + g.name + " in " + req.region);
      if (g.price > req.max_price_yuan_per_hr) throw new Error("409 price ¥" + g.price.toFixed(2) + "/hr exceeds max ¥" + req.max_price_yuan_per_hr.toFixed(2) + "/hr");
      st.idle_gpus -= 1;
      node = this.autodlNode(req.name, req.gpu_spec, req.region, "", req.role, 0, "");
      node.status = "starting";
      node.tailscale.enabled = req.join_tailscale;
    } else {
      if (this.colab.breaker) throw new Error("423 colab circuit breaker tripped: " + this.colab.reason);
      node = this.colabNode(req.name, COLAB_GPU[req.gpu_spec] ? req.gpu_spec : "T4", "", req.role, "", 0, 0, 0, "");
      node.status = "starting";
      node.machine_shape = req.high_mem ? "High-RAM" : "Standard";
      node.keepalive.state = "PENDING";
      node.tailscale = { enabled: req.join_tailscale, ip: "", hostname: "gpufleet-" + req.name, device_id: "", online: false, mode: "userspace", relay: "", last_seen_at: "" };
    }
    this.fleet.push(node);
    this.emit({
      kind: "provision", provider: req.provider, node_id: node.id,
      message: req.provider === "autodl" ? "instance/pro/create " + req.gpu_spec + " @ " + req.region + " → " + node.provider_id : "colab new --gpu " + req.gpu_spec + (req.high_mem ? " --high-mem" : "") + " (manual)",
      detail: "max=¥" + req.max_price_yuan_per_hr.toFixed(2) + "/hr image=" + (req.image_uuid || "-") + " tags=" + (req.tailscale_tags.join(",") || "-"),
    });
    this.bootNode(node, req.provider === "autodl" ? 8 * SEC : 5 * SEC);
    const preview = renderBootstrap({ hostname: node.tailscale.hostname, provider: req.provider, tags: req.tailscale_tags, socks5_port: 1055, http_proxy_port: 1056 });
    return { ok: true, node: clone(node), bootstrap_script: preview.shell_script };
  }

  async action(id: string, action: NodeAction): Promise<ActionResponse> {
    this.guard();
    const n = this.fleet.find((x) => x.id === id);
    if (!n) throw new Error("404 node " + id + " not found");
    const steps: string[] = [];
    const ev = (message: string, detail = "", level = "info") => this.emit({ kind: "action_" + action, provider: n.provider, node_id: n.id, slot_id: n.slot_id, level, message, detail });
    switch (action) {
      case "ping_keepalive": {
        if (n.provider !== "colab") throw new Error("400 ping_keepalive only applies to colab nodes");
        if (n.status !== "running" && n.status !== "degraded") throw new Error("409 node is " + n.status);
        await sleep(700);
        this.heartbeat(n, "ls", true);
        steps.push("colab ls OK");
        break;
      }
      case "power_off": {
        if (n.provider !== "autodl") throw new Error("400 power_off only applies to autodl nodes");
        if (n.status !== "running") throw new Error("409 cannot power_off from " + n.status);
        n.status = "shutting_down";
        n.lifecycle_step = "power_off";
        ev("instance/pro/power_off " + n.provider_id, "data=null");
        steps.push("power_off requested");
        this.later(() => (n.lifecycle_step = "shutting_down"), 1500);
        this.later(() => {
          n.status = "shutdown";
          n.lifecycle_step = "shutdown";
          n.tailscale.online = false;
          ev("instance/pro/status → shutdown", "GET ?instance_uuid=" + n.provider_id);
        }, 5000);
        break;
      }
      case "power_on": {
        if (n.provider !== "autodl") throw new Error("400 power_on only applies to autodl nodes");
        if (n.status !== "shutdown" || n.lifecycle_step === "released") throw new Error("409 cannot power_on from " + n.status);
        n.status = "starting";
        n.lifecycle_step = "";
        ev("instance/pro/power_on " + n.provider_id, 'payload="gpu"');
        steps.push('power_on requested (payload="gpu")');
        this.bootNode(n, 6 * SEC);
        break;
      }
      case "rejoin_tailscale": {
        if (!n.tailscale.enabled) throw new Error("400 tailscale not enabled for this node");
        if (n.status !== "running") throw new Error("409 node is " + n.status);
        n.tailscale.online = false;
        ev("tailscale up re-issued with fresh ephemeral key", "authkey=<EPHEMERAL_AUTHKEY> ttl=10m");
        steps.push("ephemeral authkey minted (10m, one-off)", "tailscale up re-issued");
        this.later(() => this.joinTailnet(n), 3500);
        break;
      }
      case "safe_release": {
        if (n.lifecycle_step === "releasing" || n.lifecycle_step === "released") throw new Error("409 release already in progress");
        if (n.provider === "colab") {
          n.status = "shutting_down";
          n.lifecycle_step = "releasing";
          ev("scheduler: colab stop -s " + n.name, "keepalive supervisor has no stop permission; the scheduler issues stop");
          await sleep(2500);
          n.status = "shutdown";
          n.lifecycle_step = "released";
          steps.push("colab stop issued by scheduler", "session released");
        } else {
          if (n.status !== "shutdown") {
            n.status = "shutting_down";
            n.lifecycle_step = "power_off";
            ev("safe_release: instance/pro/power_off " + n.provider_id, "release is rejected unless status == shutdown");
            steps.push("power_off requested");
            await sleep(1800);
            n.lifecycle_step = "shutting_down";
            ev("polling instance/pro/status → shutting_down", "GET ?instance_uuid=" + n.provider_id, "debug");
            await sleep(3200);
          }
          n.status = "shutdown";
          n.lifecycle_step = "shutdown";
          ev("instance/pro/status → shutdown", "precondition for release satisfied");
          steps.push("status=shutdown confirmed");
          await sleep(1500);
          n.lifecycle_step = "releasing";
          ev("instance/pro/release " + n.provider_id);
          await sleep(1800);
          n.lifecycle_step = "released";
          steps.push("instance released");
        }
        if (n.tailscale.enabled && n.tailscale.device_id) {
          n.tailscale.online = false;
          this.devicesGone.add(n.id);
          this.emit({ kind: "tailscale_remove", provider: "tailscale", node_id: n.id, message: "device " + n.tailscale.hostname + " removed from tailnet", detail: n.tailscale.device_id });
          steps.push("tailscale device removed");
        }
        this.updateSlotStates();
        this.later(() => {
          this.fleet = this.fleet.filter((x) => x !== n);
          this.updateSlotStates();
        }, 25 * SEC);
        break;
      }
    }
    return { ok: true, action, node: clone(n), steps };
  }

  async stock(regions?: string[]): Promise<StockResponse> {
    this.guard();
    const items = regions?.length ? this.stockItems.filter((s) => regions.includes(s.region)) : this.stockItems;
    return { checked_at: iso(this.stockAt), autodl_stock: clone(items), colab_probes: clone(this.probes) };
  }

  async slots(): Promise<Slot[]> {
    this.guard();
    return clone(this.slotList);
  }

  async putSlots(slots: Slot[]): Promise<Slot[]> {
    this.guard();
    await sleep(350);
    const ids = new Set<string>();
    for (const s of slots) {
      if (!s.id.trim()) throw new Error("400 slot id is required");
      if (ids.has(s.id)) throw new Error("400 duplicate slot id " + s.id);
      ids.add(s.id);
      if (s.target_count < 0 || s.target_count > 8) throw new Error("400 " + s.id + ": target_count must be 0..8");
      if (!s.candidates.length) throw new Error("400 " + s.id + ": at least one candidate");
      for (const c of s.candidates) {
        if (c.provider === "autodl" && !specInfo(c.gpu)) throw new Error("400 " + s.id + ': "' + c.gpu + '" is not a gpu_spec_uuid');
        if (c.provider === "autodl" && !(c.max_price_yuan && c.max_price_yuan > 0)) throw new Error("400 " + s.id + ": autodl candidate needs max_price_yuan");
      }
    }
    const prev = new Map(this.slotList.map((s) => [s.id, s]));
    this.slotList = slots.map((s) => {
      const old = prev.get(s.id);
      return { ...clone(s), assigned_node_ids: old?.assigned_node_ids ?? [], last_attempt_at: old?.last_attempt_at ?? "", last_error: old?.last_error ?? "", state: old?.state ?? "hunting" };
    });
    this.updateSlotStates();
    this.emit({ kind: "slot_update", message: "desired slots updated (" + slots.length + " slots)", detail: slots.map((s) => s.id + "×" + s.target_count).join(" ") });
    return clone(this.slotList);
  }

  async reconcile(): Promise<ReconcileResponse> {
    this.guard();
    await sleep(500);
    const actions: string[] = [];
    const now = Date.now();
    for (const s of this.slotList) {
      const have = s.assigned_node_ids.length;
      if (have > s.target_count) {
        actions.push(s.id + ": " + have + "/" + s.target_count + " over target — surplus kept, release via safe_release");
        continue;
      }
      if (have >= s.target_count) {
        actions.push(s.id + ": satisfied " + have + "/" + s.target_count);
        continue;
      }
      const wait = Math.max(0, Math.round((this.colab.nextWindowAt - now) / 1000));
      if (s.candidates.some((c) => c.provider === "colab")) {
        actions.push(
          this.colab.breaker
            ? s.id + ": colab skipped — circuit breaker tripped (" + this.colab.reason + ")"
            : s.id + ": colab paced — next window #" + (this.colab.windowIndex + 1) + " in " + Math.floor(wait / 60) + "m" + String(wait % 60).padStart(2, "0") + "s, no out-of-grid probe",
        );
      }
      let need = s.target_count - have;
      for (const c of s.candidates) {
        if (need <= 0 || c.provider !== "autodl") continue;
        const g = specInfo(c.gpu);
        const st = this.stockItems.find((x) => x.region === c.region && x.spec_uuid_hint === c.gpu);
        const max = c.max_price_yuan ?? 0;
        if (!g || !st || st.idle_gpus === 0) {
          actions.push(s.id + ": autodl " + c.gpu + " @ " + c.region + " — no idle stock, next candidate");
          continue;
        }
        if (g.price > max) {
          actions.push(s.id + ": autodl " + c.gpu + " @ " + c.region + " — ¥" + g.price.toFixed(2) + "/hr > max ¥" + max.toFixed(2) + ", skipped");
          continue;
        }
        while (need > 0 && st.idle_gpus > 0) {
          st.idle_gpus -= 1;
          const node = this.autodlNode(s.role + "-" + c.gpu.toLowerCase() + "-" + hex(3), c.gpu, c.region ?? "westDC2", s.id, s.role, 0, "");
          node.status = "starting";
          node.tailscale.enabled = s.join_tailscale;
          this.fleet.push(node);
          s.assigned_node_ids.push(node.id);
          s.last_attempt_at = iso(now);
          s.last_error = "";
          this.emit({ kind: "fallback", provider: "autodl", node_id: node.id, slot_id: s.id, message: "waterfall fallback → AutoDL " + c.gpu + " @ " + c.region + " ≤ ¥" + max.toFixed(2) + "/hr", detail: "instance/pro/create → " + node.provider_id });
          actions.push(s.id + ": fallback → autodl " + c.gpu + " @ " + c.region + " ≤ ¥" + max.toFixed(2) + "/hr, created " + node.provider_id);
          this.bootNode(node, 8 * SEC);
          need -= 1;
        }
      }
      if (need > 0) actions.push(s.id + ": still " + (s.target_count - need) + "/" + s.target_count + ", waiting");
    }
    this.updateSlotStates();
    this.emit({ kind: "reconcile", message: "reconcile (manual): " + actions.length + " actions", detail: "trigger=POST /api/v1/reconcile" });
    return { ok: true, reconciled_at: iso(now), actions };
  }

  async devices(): Promise<TailscaleDevice[]> {
    this.guard();
    return this.fleet
      .filter((n) => n.tailscale.enabled && n.tailscale.device_id && !this.devicesGone.has(n.id))
      .map((n) => ({
        id: n.tailscale.device_id, hostname: n.tailscale.hostname, name: n.tailscale.hostname + ".tail-example.ts.net", ip: n.tailscale.ip,
        tags: ["tag:homelab", "tag:gpufleet"], ephemeral: true, online: n.tailscale.online, last_seen: n.tailscale.last_seen_at, client_version: "1.90.6",
      }));
  }

  async bootstrapPreview(req: BootstrapPreviewRequest): Promise<BootstrapPreview> {
    this.guard();
    await sleep(120);
    return renderBootstrap(req);
  }

  async recentEvents(): Promise<FleetEvent[]> {
    this.guard();
    return clone(this.events);
  }

  subscribe(onEvent: (e: FleetEvent) => void, onStatus?: (s: StreamStatus) => void) {
    this.listeners.add(onEvent);
    onStatus?.(this.auth.expired || !this.auth.user ? "closed" : "open");
    return () => {
      this.listeners.delete(onEvent);
      onStatus?.("closed");
    };
  }

  // ---------------------------------------------------------------- 登录与凭据
  async authSession(): Promise<AuthSession> {
    if (this.auth.user && !this.auth.expired && Date.now() > this.auth.expiresAt) this.expireSession();
    const ok = !!this.auth.user && !this.auth.expired;
    return {
      authenticated: ok, auth_required: true, session_expired: this.auth.expired, expired_email: this.auth.expiredEmail,
      user: ok ? clone(this.auth.user) : null, expires_at: ok ? iso(this.auth.expiresAt) : "", resend_configured: false, demo_mode: true,
      auth_method: ok ? "session" : "none", scope: ok ? "full" : undefined,
    };
  }

  async sendCode(email: string): Promise<SendCodeResponse> {
    await sleep(450);
    const e = email.trim().toLowerCase();
    if (!/^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(e)) throw new Error("400 invalid email");
    const prev = this.auth.codes.get(e);
    if (prev && Date.now() - prev.sentAt < 60 * SEC) throw new Error("429 cooldown " + Math.ceil((60 * SEC - (Date.now() - prev.sentAt)) / 1000) + "s");
    const code = String(Math.floor(100000 + Math.random() * 900000));
    this.auth.codes.set(e, { code, until: Date.now() + 10 * MIN, sentAt: Date.now() });
    return { ok: true, expires_in_sec: 600, cooldown_sec: 60, demo_code: code };
  }

  async verifyCode(email: string, code: string): Promise<VerifyCodeResponse> {
    await sleep(400);
    const e = email.trim().toLowerCase();
    const rec = this.auth.codes.get(e);
    if (!rec || Date.now() > rec.until) throw new Error("400 code expired, send a new one");
    if (rec.code !== code.trim()) throw new Error("400 code mismatch");
    this.auth.codes.delete(e);
    this.auth.user = { email: e, role: "admin" };
    this.auth.expired = false;
    this.auth.expiredEmail = "";
    this.auth.expiresAt = Date.now() + 12 * 60 * MIN;
    this.emit({ kind: "auth_login", message: e + " signed in", detail: "session 12h · cookie gpufleet_session (HttpOnly)" });
    return { ok: true, user: clone(this.auth.user), expires_at: iso(this.auth.expiresAt) };
  }

  async logout(): Promise<void> {
    await sleep(200);
    this.auth.user = null;
    this.auth.expired = false;
    this.auth.expiredEmail = "";
  }

  async providersAuth(): Promise<ProvidersAuth> {
    this.guard();
    this.prov.autodl.available_yuan = Math.round(this.autodl.assets - this.autodl.blocked) / 1000;
    return clone(this.prov);
  }

  async colabAuthStart(force: boolean): Promise<ColabAuthStart> {
    this.guard();
    await sleep(500);
    if (this.prov.colab.status === "ok" && !force) return { ok: true, status: "ok", auth_url: "" };
    const url = "https://accounts.google.com/o/oauth2/auth?client_id=DEMO_CLIENT_ID.apps.googleusercontent.com&redirect_uri=urn:ietf:wg:oauth:2.0:oob&response_type=code&scope=openid+email+colaboratory&state=" + hex(8);
    this.prov.colab = { status: "awaiting_code", auth_mode: "oauth2", auth_url: url, message: "waiting for authorization code" };
    this.emit({ kind: "colab_auth", provider: "colab", message: "oauth2 re-authorization started", detail: "status=awaiting_code" });
    return { ok: true, status: "awaiting_code", auth_url: url };
  }

  async colabAuthComplete(code: string): Promise<{ ok: boolean; balance_cu: number }> {
    this.guard();
    await sleep(700);
    if (this.prov.colab.status !== "awaiting_code") throw new Error("409 no authorization in progress, generate a link first");
    if (code.trim().length < 8) throw new Error("400 invalid_grant: malformed authorization code");
    this.prov.colab = { status: "ok", auth_mode: "oauth2", auth_url: "", message: "" };
    this.emit({ kind: "colab_auth", provider: "colab", message: "oauth2 token refreshed · colab usage OK", detail: "balance=" + this.colab.balance.toFixed(2) + " CU" });
    return { ok: true, balance_cu: round2(this.colab.balance) };
  }

  async putCredentials(c: CredentialsUpdate): Promise<void> {
    this.guard();
    await sleep(500);
    const parts: string[] = [];
    if (c.autodl_token !== undefined) {
      if (c.autodl_token.length < 8) throw new Error("400 autodl_token looks invalid");
      this.prov.autodl = { ...this.prov.autodl, status: "ok", configured: true };
      parts.push("autodl_token");
    }
    if (c.tailscale_client_id !== undefined || c.tailscale_client_secret !== undefined) {
      if (!c.tailscale_client_id || !c.tailscale_client_secret) throw new Error("400 tailscale client id and secret are both required");
      this.prov.tailscale = { status: "ok", configured: true, tailnet: c.tailscale_tailnet || this.prov.tailscale.tailnet };
      parts.push("tailscale oauth");
    } else if (c.tailscale_tailnet) {
      this.prov.tailscale.tailnet = c.tailscale_tailnet;
      parts.push("tailnet");
    }
    this.emit({ kind: "credentials_rotated", message: "credentials hot-swapped in memory: " + (parts.join(", ") || "nothing"), detail: "values never echoed" });
  }

  async apiKeys(): Promise<ApiKeyItem[]> {
    this.guard();    await sleep(160);
    return clone(this.keys);
  }

  async createApiKey(req: CreateApiKeyRequest): Promise<CreateApiKeyResponse> {
    this.guard();
    await sleep(350);
    const name = req.name.trim();
    if (!name) throw new Error("400 api key name is required");
    if (name.length > 80) throw new Error("400 api key name exceeds 80 characters");
    const scope = req.scope || "full";
    if (scope !== "full" && scope !== "read") throw new Error("400 scope must be full or read");
    const ttl = req.ttl_days ?? 0;
    if (ttl < 0) throw new Error("400 ttl_days must be >= 0");
    const token = "gpf_sim_" + hex(32);
    const now = Date.now();
    const key: ApiKeyItem = {
      id: "key_" + hex(12), name, prefix: token.slice(0, 12) + "...", scope, source: "managed", created_by: this.auth.user?.email ?? "local",
      created_at: iso(now), expires_at: ttl > 0 ? iso(now + ttl * 24 * 60 * MIN) : "", last_used_at: "",
    };
    this.keys.push(key);
    // 事件流只记名称与前缀，明文绝不进入事件
    this.emit({ kind: "api_key_created", message: "api key minted: " + name + " (" + scope + ")", detail: key.prefix + " · " + (ttl > 0 ? "ttl " + ttl + "d" : "no expiry") });
    return { ok: true, token, key: clone(key) };
  }

  async revokeApiKey(id: string): Promise<void> {
    this.guard();
    await sleep(250);
    const k = this.keys.find((x) => x.id === id);
    if (!k) throw new Error("404 auth: api key not found");
    if (k.source === "env") throw new Error("400 auth: static environment api key cannot be revoked via API");
    this.keys = this.keys.filter((x) => x.id !== id);
    this.emit({ kind: "api_key_revoked", level: "warn", message: "api key revoked: " + k.name, detail: k.prefix });
  }

  // ---------------------------------------------------------------- 仅模拟：故障注入
  expireSession() {
    if (!this.auth.user) return;
    this.auth.expired = true;
    this.auth.expiredEmail = this.auth.user.email;
    this.auth.user = null;
  }
  expireColabAuth() {
    this.prov.colab = { status: "expired", auth_mode: "oauth2", auth_url: "", message: "invalid_grant: Token has been expired or revoked." };
    this.emit({ kind: "colab_auth", provider: "colab", level: "error", message: "colab usage → 401 · oauth2 token expired", detail: "keepalive & probes paused until re-authorized" });
  }
  injectBreaker(code: 412 | 429) {
    this.colab.breaker = true;
    this.colab.reason = code === 412 ? "412 Precondition Failed on colab new" : "429 Too Many Requests on colab new";
    this.probeQueue = [];
    this.emit({ kind: "circuit_breaker", provider: "colab", level: "error", message: "HARD circuit breaker tripped: " + code, detail: "all colab new halted; no retry until operator reset" });
    this.updateSlotStates();
  }
  resetBreaker() {
    if (!this.colab.breaker) return;
    this.colab.breaker = false;
    this.colab.reason = "";
    this.emit({ kind: "circuit_breaker", provider: "colab", message: "circuit breaker reset by operator (sim)", detail: "resumes at next 15m window" });
    this.updateSlotStates();
  }
  forceWindow() {
    this.colab.nextWindowAt = Date.now() + 1500;
  }
  dropNode(): boolean {
    const n = this.fleet.find((x) => x.provider === "colab" && x.status === "running");
    if (!n) return false;
    n.status = "degraded";
    n.keepalive.state = "RETRY";
    n.keepalive.consecutive_failures = 2;
    n.keepalive.last_error = "colab ls: 404 session not found";
    this.emit({ kind: "keepalive_fail", provider: "colab", node_id: n.id, slot_id: n.slot_id, level: "warn", message: "colab ls heartbeat failed (2)", detail: n.keepalive.last_error });
    this.later(() => {
      if (n.status !== "degraded") return;
      n.status = "lost";
      n.keepalive.state = "LOST";
      n.keepalive.lost_streak = 3;
      n.keepalive.consecutive_failures = 3;
      n.tailscale.online = false;
      this.emit({ kind: "node_lost", provider: "colab", node_id: n.id, slot_id: n.slot_id, level: "error", message: n.name + " lost: server confirms session gone (keepalive never calls stop)", detail: "slot returns to hunting" });
      this.updateSlotStates();
    }, 8 * SEC);
    return true;
  }
}

function round2(x: number) {
  return Math.round(x * 100) / 100;
}

const BT = String.fromCharCode(96);

export function renderBootstrap(req: BootstrapPreviewRequest): BootstrapPreview {
  const tags = req.tags.filter(Boolean).join(",") || "tag:homelab";
  const host = req.hostname || "gpufleet-node";
  const sock = "/var/run/tailscale/tailscaled.sock";
  const shell = [
    "#!/usr/bin/env bash",
    "# gpufleet · tailscale bootstrap (preview) · provider=" + req.provider + " · host=" + host,
    "# 容器默认没有 /dev/net/tun：使用 userspace-networking，并在本地暴露 SOCKS5 / HTTP 代理。",
    "set -euo pipefail",
    "",
    "# 预览只含占位符；真实的 10 分钟一次性 Ephemeral AuthKey 只在开通时由控制面注入。",
    'TS_AUTHKEY="$' + '{TS_AUTHKEY:-<EPHEMERAL_AUTHKEY>}"',
    "",
    "if ! command -v tailscaled >/dev/null 2>&1; then",
    "  curl -fsSL https://tailscale.com/install.sh | sh",
    "fi",
    "",
    "mkdir -p /var/lib/tailscale /var/run/tailscale",
    "nohup tailscaled \\",
    "  --tun=userspace-networking \\",
    "  --socks5-server=localhost:" + req.socks5_port + " \\",
    "  --outbound-http-proxy-listen=localhost:" + req.http_proxy_port + " \\",
    "  --state=/var/lib/tailscale/tailscaled.state \\",
    "  --socket=" + sock + " \\",
    "  >/var/log/tailscaled.log 2>&1 &",
    "",
    "for _ in $(seq 1 30); do [ -S " + sock + " ] && break; sleep 1; done",
    "",
    "tailscale --socket=" + sock + " up \\",
    '  --authkey="$TS_AUTHKEY" \\',
    "  --hostname=" + host + " \\",
    "  --advertise-tags=" + tags + " \\",
    "  --accept-dns=false",
    "",
    "# 容器内访问 tailnet 走本地代理",
    'echo "export ALL_PROXY=socks5h://localhost:' + req.socks5_port + '" >> ~/.bashrc',
    'echo "export HTTP_PROXY=http://localhost:' + req.http_proxy_port + " HTTPS_PROXY=http://localhost:" + req.http_proxy_port + '" >> ~/.bashrc',
    "tailscale --socket=" + sock + " ip -4",
  ].join("\n");
  const py = [
    "# gpufleet · tailscale bootstrap for Colab (preview) — run via " + BT + "colab exec -s <session>" + BT,
    "import os, subprocess, time, pathlib",
    "",
    'authkey = os.environ.get("TS_AUTHKEY", "<EPHEMERAL_AUTHKEY>")  # placeholder; injected at provision time',
    'if subprocess.run(["which", "tailscaled"], capture_output=True).returncode != 0:',
    '    subprocess.run("curl -fsSL https://tailscale.com/install.sh | sh", shell=True, check=True)',
    "",
    'pathlib.Path("/var/lib/tailscale").mkdir(parents=True, exist_ok=True)',
    "subprocess.Popen([",
    '    "tailscaled", "--tun=userspace-networking",',
    '    "--socks5-server=localhost:' + req.socks5_port + '",',
    '    "--outbound-http-proxy-listen=localhost:' + req.http_proxy_port + '",',
    '    "--state=/var/lib/tailscale/tailscaled.state",',
    '], stdout=open("/var/log/tailscaled.log", "a"), stderr=subprocess.STDOUT)',
    "time.sleep(3)",
    "subprocess.run([",
    '    "tailscale", "up", f"--authkey={authkey}",',
    '    "--hostname=' + host + '", "--advertise-tags=' + tags + '", "--accept-dns=false",',
    "], check=True)",
    'os.environ["ALL_PROXY"] = "socks5h://localhost:' + req.socks5_port + '"',
    'print(subprocess.run(["tailscale", "ip", "-4"], capture_output=True, text=True).stdout)',
  ].join("\n");
  return { shell_script: shell, colab_python: py };
}
