// 真实后端：REST JSON + SSE。所有路径以 /api/v1 为前缀，开发时由 Vite 代理到 127.0.0.1:8090。
// 一律携带 Cookie（gpufleet_session 为 HttpOnly，前端读不到也不保存）。
import { failAuth } from "./auth";
import type {
  ActionResponse, ApiKeyItem, AuthSession, BootstrapPreview, BootstrapPreviewRequest, ColabAuthStart, CreateApiKeyRequest, CreateApiKeyResponse, CredentialsUpdate, FleetApi, FleetEvent,
  FleetNode, Health, NodeAction, Overview, ProvidersAuth, ProvisionRequest, ProvisionResponse, ReconcileResponse, SendCodeResponse,
  Slot, StockResponse, StreamStatus, TailscaleDevice, VerifyCodeResponse,
} from "./types";

const BASE = "/api/v1";

export class ApiError extends Error {
  constructor(public status: number, message: string) {
    super(message);
  }
}

async function call<T>(path: string, init?: RequestInit & { timeoutMs?: number }): Promise<T> {
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), init?.timeoutMs ?? 15000);
  try {
    const res = await fetch(BASE + path, {
      ...init,
      credentials: "include",
      signal: ctrl.signal,
      headers: { Accept: "application/json", ...(init?.body ? { "Content-Type": "application/json" } : {}), ...init?.headers },
    });
    const text = await res.text();
    let data: unknown = undefined;
    try {
      data = text ? JSON.parse(text) : undefined;
    } catch {
      data = undefined;
    }
    // /auth/* 的 401 是验证码错误之类的业务失败，不是会话失效
    if (res.status === 401 && !path.startsWith("/auth/")) throw failAuth(data as Parameters<typeof failAuth>[0]);
    if (!res.ok) {
      const msg = (data && typeof data === "object" && "error" in data && String((data as { error: unknown }).error)) || text.slice(0, 200) || res.statusText;
      throw new ApiError(res.status, res.status + " " + msg);
    }
    return data as T;
  } finally {
    clearTimeout(timer);
  }
}

const post = (body: unknown): RequestInit => ({ method: "POST", body: JSON.stringify(body) });

// Go 的 nil 切片序列化为 null：入口处统一补成空数组
const arr = <T,>(x: T[] | null | undefined): T[] => x ?? [];
const normSlot = (s: Slot): Slot => ({ ...s, candidates: arr(s.candidates), assigned_node_ids: arr(s.assigned_node_ids) });
const normStock = (s: StockResponse): StockResponse => ({ ...s, autodl_stock: arr(s.autodl_stock), colab_probes: arr(s.colab_probes) });
const normDevice = (d: TailscaleDevice): TailscaleDevice => ({ ...d, tags: arr(d.tags) });

export function createLiveApi(): FleetApi {
  return {
    kind: "live",
    health: () => call<Health>("/health", { timeoutMs: 2500 }),
    overview: () => call<Overview>("/overview"),
    nodes: async () => (await call<{ nodes: FleetNode[] | null }>("/nodes")).nodes ?? [],
    provision: (req: ProvisionRequest) => call<ProvisionResponse>("/nodes/provision", post(req)),
    action: (id: string, action: NodeAction) => call<ActionResponse>("/nodes/" + encodeURIComponent(id) + "/action", { ...post({ action }), timeoutMs: 120000 }),
    stock: async (regions?: string[]) =>
      normStock(await call<StockResponse>("/pools/stock" + (regions?.length ? "?regions=" + encodeURIComponent(regions.join(",")) : ""), { timeoutMs: 30000 })),
    slots: async () => arr((await call<{ slots: Slot[] | null }>("/slots")).slots).map(normSlot),
    putSlots: async (slots: Slot[]) => arr((await call<{ slots: Slot[] | null }>("/slots", { method: "PUT", body: JSON.stringify({ slots }) })).slots ?? slots).map(normSlot),
    reconcile: () => call<{ ok: boolean; reconciled_at: string; actions: string[] | null }>("/reconcile", { method: "POST", timeoutMs: 60000 }).then((r): ReconcileResponse => ({ ...r, actions: r.actions ?? [] })),
    devices: async () => arr((await call<{ devices: TailscaleDevice[] | null }>("/tailscale/devices")).devices).map(normDevice),
    bootstrapPreview: (req: BootstrapPreviewRequest) => call<BootstrapPreview>("/tailscale/bootstrap-preview", post(req)),
    recentEvents: async () => (await call<{ events: FleetEvent[] | null }>("/events/recent")).events ?? [],

    authSession: () => call<AuthSession>("/auth/session", { timeoutMs: 5000 }),
    sendCode: (email: string) => call<SendCodeResponse>("/auth/send-code", post({ email })),
    verifyCode: (email: string, code: string) => call<VerifyCodeResponse>("/auth/verify-code", post({ email, code })),
    logout: async () => {
      await call<{ ok: boolean }>("/auth/logout", { method: "POST" });
    },
    providersAuth: () => call<ProvidersAuth>("/providers/auth"),
    colabAuthStart: (force: boolean) => call<ColabAuthStart>("/providers/colab/auth/start", post({ force })),
    colabAuthComplete: (code: string) => call<{ ok: boolean; balance_cu: number }>("/providers/colab/auth/complete", post({ code })),
    putCredentials: async (c: CredentialsUpdate) => {
      await call<{ ok: boolean }>("/providers/credentials", { method: "PUT", body: JSON.stringify(c) });
    },
    apiKeys: async () => arr((await call<{ keys: ApiKeyItem[] | null }>("/auth/keys")).keys),
    createApiKey: (req: CreateApiKeyRequest) => call<CreateApiKeyResponse>("/auth/keys", post(req)),
    revokeApiKey: async (id: string) => {
      await call<{ ok: boolean }>("/auth/keys/" + encodeURIComponent(id), { method: "DELETE" });
    },

    subscribe(onEvent: (e: FleetEvent) => void, onStatus?: (s: StreamStatus) => void) {
      onStatus?.("connecting");
      const es = new EventSource(BASE + "/events", { withCredentials: true });
      const handle = (msg: MessageEvent) => {
        try {
          onEvent(JSON.parse(msg.data) as FleetEvent);
        } catch {
          /* 忽略无法解析的帧 */
        }
      };
      // 后端推送 `event: fleet_event`，必须按事件名监听；onmessage 只收无名事件。
      es.addEventListener("fleet_event", handle as EventListener);
      es.onopen = () => onStatus?.("open");
      es.onerror = () => onStatus?.(es.readyState === EventSource.CLOSED ? "closed" : "retrying");
      return () => {
        es.close();
        onStatus?.("closed");
      };
    },
  };
}
