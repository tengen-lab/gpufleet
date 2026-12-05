// 统一数据钩子：按模式轮询 REST，并订阅事件流。实时与模拟走同一套 FleetApi。
// 换数据源时才清空数据；会话续期（epoch 变化）只重启轮询与 SSE，保留当前画面。
import { useCallback, useEffect, useRef, useState } from "react";
import { isAuthError } from "../api/auth";
import type { FleetApi, FleetEvent, FleetNode, Overview, ProvidersAuth, Slot, StockResponse, StreamStatus, TailscaleDevice } from "../api/types";

export interface FleetData {
  overview?: Overview;
  nodes: FleetNode[];
  slots: Slot[];
  stock?: StockResponse;
  devices: TailscaleDevice[];
  providers?: ProvidersAuth;
  events: FleetEvent[];
  stream: StreamStatus;
  error: string;
  updatedAt: number;
  loaded: boolean;
}

const MAX_EVENTS = 500;
const EMPTY: FleetData = { nodes: [], slots: [], devices: [], events: [], stream: "connecting", error: "", updatedAt: 0, loaded: false };

function mergeEvents(prev: FleetEvent[], add: FleetEvent[]) {
  const byId = new Map(prev.map((e) => [e.id, e]));
  for (const e of add) byId.set(e.id, e);
  const all = [...byId.values()].sort((a, b) => a.id - b.id);
  return all.length > MAX_EVENTS ? all.slice(all.length - MAX_EVENTS) : all;
}

/** paused：会话失效时暂停轮询，避免反复 401；epoch：续期成功后递增，重新拉取并重连 SSE。 */
export function useFleet(api: FleetApi | null, regions: string[], epoch: number, paused: boolean) {
  const [data, setData] = useState<FleetData>(EMPTY);
  const apiRef = useRef(api);
  apiRef.current = api;
  const pausedRef = useRef(paused);
  pausedRef.current = paused;
  const regionsKey = regions.join(",");

  const soft = (e: unknown) => (isAuthError(e) ? "" : e instanceof Error ? e.message : String(e));

  const loadCore = useCallback(async () => {
    const a = apiRef.current;
    if (!a || pausedRef.current) return;
    try {
      const [overview, nodes, slots] = await Promise.all([a.overview(), a.nodes(), a.slots()]);
      if (apiRef.current !== a) return;
      setData((d) => ({ ...d, overview, nodes, slots, error: "", updatedAt: Date.now(), loaded: true }));
    } catch (e) {
      if (apiRef.current !== a) return;
      const msg = soft(e);
      setData((d) => ({ ...d, error: msg, loaded: true }));
    }
  }, []);

  const loadStock = useCallback(async () => {
    const a = apiRef.current;
    if (!a || pausedRef.current) return;
    try {
      const stock = await a.stock(regionsKey ? regionsKey.split(",") : undefined);
      if (apiRef.current === a) setData((d) => ({ ...d, stock }));
    } catch {
      /* 库存失败不影响其他区块，下次轮询重试 */
    }
  }, [regionsKey]);

  const loadSide = useCallback(async () => {
    const a = apiRef.current;
    if (!a || pausedRef.current) return;
    const [devices, providers] = await Promise.allSettled([a.devices(), a.providersAuth()]);
    if (apiRef.current !== a) return;
    setData((d) => ({
      ...d,
      devices: devices.status === "fulfilled" ? devices.value : d.devices,
      providers: providers.status === "fulfilled" ? providers.value : d.providers,
    }));
  }, []);

  // 换数据源：清空
  useEffect(() => {
    setData(EMPTY);
  }, [api]);

  // 拉取 + 订阅；epoch 变化（续期成功）时重来一遍，但不清空已有数据
  useEffect(() => {
    if (!api || paused) return;
    const sim = api.kind === "sim";
    void loadCore();
    void loadSide();
    let stopped = false;
    api.recentEvents().then(
      (ev) => !stopped && setData((d) => ({ ...d, events: mergeEvents(d.events, ev) })),
      () => undefined,
    );
    const unsub = api.subscribe(
      (e) => setData((d) => ({ ...d, events: mergeEvents(d.events, [e]) })),
      (s) => !stopped && setData((d) => ({ ...d, stream: s })),
    );
    const t1 = setInterval(() => {
      if (document.visibilityState === "visible" || sim) void loadCore();
    }, sim ? 1000 : 5000);
    const t2 = setInterval(() => void loadSide(), sim ? 2000 : 15000);
    return () => {
      stopped = true;
      unsub();
      clearInterval(t1);
      clearInterval(t2);
    };
  }, [api, epoch, paused, loadCore, loadSide]);

  useEffect(() => {
    if (!api || paused) return;
    void loadStock();
    const t = setInterval(() => void loadStock(), api.kind === "sim" ? 3000 : 60000);
    return () => clearInterval(t);
  }, [api, epoch, paused, loadStock]);

  const refresh = useCallback(async () => {
    await Promise.all([loadCore(), loadSide(), loadStock()]);
  }, [loadCore, loadSide, loadStock]);

  return { data, refresh, refreshStock: loadStock };
}
