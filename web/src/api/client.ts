// 选择数据来源：?demo=1 强制本地模拟；否则探测后端 /api/v1/health，不可达则降级到模拟并说明原因。
import { isAuthError } from "./auth";
import { createLiveApi } from "./live";
import { SimFleet } from "./sim";
import type { FleetApi, Health } from "./types";

export type Resolved = { api: FleetApi; health?: Health; reason?: string };

export function wantDemo() {
  const q = new URLSearchParams(location.search);
  return q.get("demo") === "1";
}

export function setDemoParam(on: boolean) {
  const url = new URL(location.href);
  if (on) url.searchParams.set("demo", "1");
  else url.searchParams.delete("demo");
  history.replaceState(null, "", url);
}

export async function resolveApi(preferSim: boolean): Promise<Resolved> {
  if (preferSim) return { api: new SimFleet(), reason: "URL 带 ?demo=1" };
  const live = createLiveApi();
  try {
    const health = await live.health();
    if (!health || health.ok !== true) throw new Error("health.ok != true");
    return { api: live, health };
  } catch (e) {
    // 认证开启时 /health 也可能要求登录：后端是可达的，交给登录页处理
    if (isAuthError(e)) return { api: live };
    const msg = e instanceof Error ? (e.name === "AbortError" ? "请求超时" : e.message) : String(e);
    return { api: new SimFleet(), reason: "后端 /api/v1/health 不可达（" + msg + "），已切到本地模拟" };
  }
}

export function isSim(api: FleetApi | null): api is SimFleet {
  return api?.kind === "sim";
}
