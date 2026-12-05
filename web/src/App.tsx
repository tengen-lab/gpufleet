import { useCallback, useEffect, useMemo, useState } from "react";
import { authSignal, clearAuthSignal } from "./api/auth";
import { isSim, resolveApi, setDemoParam, wantDemo, type Resolved } from "./api/client";
import { SimFleet } from "./api/sim";
import type { AuthSession, FleetNode, Slot } from "./api/types";
import { LoginScreen, RenewModal } from "./components/Auth";
import { CredentialsDrawer } from "./components/Credentials";
import { EventTape } from "./components/EventTape";
import { HunterPanel } from "./components/Hunter";
import { Inspector } from "./components/Inspector";
import { NodesPanel } from "./components/Nodes";
import { ProvisionDrawer } from "./components/Provision";
import { SlotEditor, SlotsPanel } from "./components/Slots";
import { StockRadar, type ProvisionPrefill } from "./components/Stock";
import { TopBar, type Mode } from "./components/TopBar";
import { PanelGuard } from "./components/Guard";
import { Led } from "./components/ui";
import { dismissToast, toast, toasts, useStore } from "./lib/store";
import { useFleet } from "./lib/useFleet";

const DEFAULT_REGIONS = ["westDC2", "westDC3", "beijingDC2", "neimengDC1"];

export function App() {
  const [res, setRes] = useState<Resolved | null>(null);
  const [regions, setRegions] = useState<string[]>([]);
  const [seen, setSeen] = useState<string[]>(DEFAULT_REGIONS);
  const [selected, setSelected] = useState<string | null>(null);
  const [editSlots, setEditSlots] = useState(false);
  const [prov, setProv] = useState<ProvisionPrefill | null>(null);
  const [reconciling, setReconciling] = useState(false);
  const [session, setSession] = useState<AuthSession | null>(null);
  const [sessionReady, setSessionReady] = useState(false);
  const [epoch, setEpoch] = useState(0);
  const [manualRenew, setManualRenew] = useState(false);
  const [creds, setCreds] = useState<"" | "open" | "colab">("");
  const sig = useStore(authSignal);

  useEffect(() => {
    let live = true;
    resolveApi(wantDemo()).then((r) => {
      if (live) setRes(r);
      else r.api.dispose?.();
    });
    return () => {
      live = false;
    };
  }, []);

  const api = res?.api ?? null;
  // 换数据源时释放旧模拟器的计时器（不放在 effect 清理里：StrictMode 的二次挂载会误释放）
  const replace = useCallback((r: Resolved) => {
    setRes((prev) => {
      if (prev && prev.api !== r.api) prev.api.dispose?.();
      return r;
    });
  }, []);

  // 会话：换数据源时读一次；收到 401 信号时再读一次。旧后端没有 /auth/session 时视为不需要登录。
  useEffect(() => {
    if (!api) return;
    let live = true;
    setSessionReady(false);
    clearAuthSignal();
    api.authSession().then(
      (s) => live && (setSession(s), setSessionReady(true)),
      () => live && (setSession(null), setSessionReady(true)),
    );
    return () => {
      live = false;
    };
  }, [api]);
  useEffect(() => {
    if (!api || sig.seq === 0) return;
    api.authSession().then(setSession, () => undefined);
  }, [api, sig.seq]);

  const needLogin = !!session && session.auth_required && !session.authenticated && !session.session_expired && !sig.expired;
  const expired = !!session?.session_expired || sig.expired;
  const renewOpen = !needLogin && (expired || manualRenew);
  const fleetApi = sessionReady && !needLogin ? api : null;
  const { data, refresh, refreshStock } = useFleet(fleetApi, regions, epoch, expired);

  useEffect(() => {
    const rs = data.stock?.autodl_stock.map((s) => s.region) ?? [];
    if (rs.some((r) => !seen.includes(r))) setSeen((s) => [...new Set([...s, ...rs])]);
  }, [data.stock, seen]);

  const mode: Mode = !api || isSim(api) ? "sim" : res?.health?.demo_mode || data.overview?.demo_mode ? "live-demo" : "live";

  const signedIn = useCallback((s: AuthSession) => {
    clearAuthSignal();
    setSession(s);
    setManualRenew(false);
    setEpoch((e) => e + 1);
    toast({ tone: "ok", title: "已登录 " + (s.user?.email ?? "") });
  }, []);

  const logout = useCallback(async () => {
    if (!api) return;
    try {
      await api.logout();
    } finally {
      clearAuthSignal();
      setCreds("");
      setSelected(null);
      setSession(await api.authSession().catch(() => null));
    }
  }, [api]);

  const switchMode = useCallback(
    async (m: "live" | "sim") => {
      if (m === "sim") {
        if (isSim(api)) return;
        setDemoParam(true);
        setSelected(null);
        replace({ api: new SimFleet(), reason: "手动切换" });
        return;
      }
      if (api && !isSim(api)) return;
      const r = await resolveApi(false);
      if (isSim(r.api)) {
        r.api.dispose?.();
        toast({ tone: "warn", title: "后端不可达", lines: [r.reason ?? ""] });
        return;
      }
      setDemoParam(false);
      setSelected(null);
      replace(r);
      toast({ tone: "ok", title: "已连接 gpufleet " + (r.health?.version ?? "") });
    },
    [api, replace],
  );

  const reconcile = useCallback(async () => {
    if (!api) return;
    setReconciling(true);
    try {
      const r = await api.reconcile();
      toast({ tone: "ok", title: "协调完成 · " + r.actions.length + " 项", lines: r.actions }, 10000);
      await refresh();
    } catch (e) {
      toast({ tone: "crit", title: "协调失败", lines: [e instanceof Error ? e.message : String(e)] });
    } finally {
      setReconciling(false);
    }
  }, [api, refresh]);

  const saveSlots = useCallback(
    async (s: Slot[]) => {
      if (!api) throw new Error("未连接");
      await api.putSlots(s);
      toast({ tone: "ok", title: "槽位已保存", lines: s.map((x) => x.id + " × " + x.target_count) });
      await refresh();
    },
    [api, refresh],
  );

  const provisioned = useCallback(
    (n: FleetNode) => {
      setProv(null);
      setSelected(n.id);
      toast({ tone: "ok", title: "已开通 " + n.name, lines: [n.id + " · " + n.status] });
      void refresh();
    },
    [refresh],
  );

  const node = useMemo(() => data.nodes.find((n) => n.id === selected) ?? null, [data.nodes, selected]);
  const breaker = !!data.overview?.colab.circuit_breaker_tripped;
  const colabAuth = data.providers?.colab.status ?? data.overview?.colab.auth_status;
  const colabAuthBad = colabAuth === "expired" || colabAuth === "error";

  if (api && needLogin) {
    return (
      <>
        <LoginScreen api={api} onDone={signedIn} onSim={() => void switchMode("sim")} />
        <Toasts />
      </>
    );
  }

  return (
    <>
      <TopBar
        ov={data.overview}
        mode={mode}
        stream={data.stream}
        error={data.error}
        onMode={switchMode}
        onReconcile={reconcile}
        reconciling={reconciling}
        session={session}
        onCreds={() => setCreds("open")}
        onLogout={() => void logout()}
        onRenew={() => setManualRenew(true)}
        colabAuth={colabAuthBad ? String(colabAuth) : ""}
        onReauth={() => setCreds("colab")}
      />
      {colabAuthBad && (
        <div className="banner banner-warn" role="alert">
          <Led tone="warn" breathe />
          <b className="mono">COLAB OAUTH {String(colabAuth).toUpperCase()}</b>
          <span className="mono tiny">{data.providers?.colab.message}</span>
          <button type="button" className="btn btn-solid" onClick={() => setCreds("colab")}>
            重新授权 Colab
          </button>
        </div>
      )}
      {mode === "sim" && api && <SimBanner reason={res?.reason} sim={api as unknown as SimFleet} />}
      {mode === "live-demo" && (
        <div className="banner banner-demo">
          <b>后端演示</b> <code>gpufleet serve --demo</code>
        </div>
      )}
      {mode !== "sim" && data.error && (
        <div className="banner banner-crit" role="alert">
          <Led tone="crit" breathe /> <b>连接中断</b> <code>{data.error}</code>
        </div>
      )}
      <main className="deck" id="main" inert={renewOpen ? true : undefined}>
        {!data.loaded ? (
          <p className="booting mono">{res ? "读取控制面…" : "探测 /api/v1/health …"}</p>
        ) : (
          <>
            <div className="row row-a">
              <PanelGuard name="SLOTS">
                <SlotsPanel slots={data.slots} nodes={data.nodes} stock={data.stock} onEdit={() => setEditSlots(true)} breaker={breaker} />
              </PanelGuard>
              <PanelGuard name="COLAB HUNTER">
                <HunterPanel ov={data.overview} nodes={data.nodes} events={data.events} stock={data.stock} providers={data.providers} onReauth={() => setCreds("colab")} />
              </PanelGuard>
            </div>
            <PanelGuard name="ROSTER">
              <NodesPanel nodes={data.nodes} devices={data.devices} selected={selected} onSelect={setSelected} onProvision={() => setProv({ provider: "autodl" })} />
            </PanelGuard>
            <div className="row row-c">
              <PanelGuard name="STOCK RADAR">
                <StockRadar stock={data.stock} regions={regions} allRegions={seen} onRegions={setRegions} onPick={setProv} onRefresh={() => void refreshStock()} />
              </PanelGuard>
              <PanelGuard name="EVENT TAPE">
                <EventTape events={data.events} stream={data.stream} live={mode !== "sim"} />
              </PanelGuard>
            </div>
          </>
        )}
      </main>
      <footer className="foot mono">
        <span>gpufleet · api v1</span>
        <span>{mode === "sim" ? "sim" : (res?.health?.version ?? "—") + " · uptime " + (res?.health?.uptime_sec ?? "—") + "s"}</span>
      </footer>

      <div className="drawers" inert={renewOpen ? true : undefined}>
      <SlotEditor open={editSlots} slots={data.slots} stock={data.stock} onClose={() => setEditSlots(false)} onSave={saveSlots} />
      <ProvisionDrawer open={!!prov} prefill={prov} api={api} stock={data.stock} onClose={() => setProv(null)} onDone={provisioned} />
      <Inspector node={node} devices={data.devices} api={api} onClose={() => setSelected(null)} onChanged={() => void refresh()} />
      <CredentialsDrawer
        open={creds !== ""}
        focus={creds === "colab" ? "colab" : ""}
        api={api}
        session={session}
        providers={data.providers}
        onClose={() => setCreds("")}
        onLogout={() => void logout()}
        onChanged={() => void refresh()}
      />
      </div>
      {renewOpen && api && <RenewModal api={api} email={session?.expired_email || sig.email || session?.user?.email || ""} onDone={signedIn} onCancel={expired ? undefined : () => setManualRenew(false)} />}
      <Toasts />
    </>
  );
}

function SimBanner({ reason, sim }: { reason?: string; sim: SimFleet }) {
  return (
    <div className="banner banner-sim" role="status">
      <span className="hazard" aria-hidden="true" />
      <b title={reason}>SIM 本地模拟</b>
      {reason && reason.startsWith("后端") && <span className="mono tiny tone-warn">/api/v1/health ✕</span>}
      <span className="grow" />
      <span className="sim-tools">
        <span className="tb-k">inject</span>
        <button type="button" className="btn btn-quiet" onClick={() => sim.injectBreaker(412)}>
          412 熔断
        </button>
        <button type="button" className="btn btn-quiet" onClick={() => sim.injectBreaker(429)}>
          429 熔断
        </button>
        <button type="button" className="btn btn-quiet" onClick={() => sim.resetBreaker()}>
          复位熔断
        </button>
        <button type="button" className="btn btn-quiet" onClick={() => sim.forceWindow()}>
          立即开窗
        </button>
        <button
          type="button"
          className="btn btn-quiet"
          onClick={() => {
            if (!sim.dropNode()) toast({ tone: "warn", title: "没有可失联的 Colab 会话" });
          }}
        >
          会话失联
        </button>
        <button type="button" className="btn btn-quiet" onClick={() => sim.expireColabAuth()}>
          Colab 授权过期
        </button>
        <button type="button" className="btn btn-quiet" onClick={() => sim.expireSession()}>
          登录过期
        </button>
      </span>
    </div>
  );
}

function Toasts() {
  const list = useStore(toasts);
  return (
    <div className="toasts" aria-live="polite">
      {list.map((t) => (
        <div key={t.id} className={"toast toast-" + t.tone}>
          <div className="toast-head">
            <Led tone={t.tone === "info" ? "off" : t.tone} />
            <b>{t.title}</b>
            <button type="button" className="btn btn-quiet" aria-label="关闭提示" onClick={() => dismissToast(t.id)}>
              ✕
            </button>
          </div>
          {t.lines && t.lines.length > 0 && (
            <ul className="mono">
              {t.lines.map((l, i) => (
                <li key={i}>{l}</li>
              ))}
            </ul>
          )}
        </div>
      ))}
    </div>
  );
}
