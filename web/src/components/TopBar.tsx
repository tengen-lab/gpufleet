// 顶栏仪表带：一排表头读总量，最右是模式开关与“立即协调”。
import { useRef } from "react";
import type { AuthSession, Overview, StreamStatus } from "../api/types";
import { milli, runway, span, ts, yuan } from "../lib/format";
import { theme, useNow, useStore, type Theme } from "../lib/store";
import { Led } from "./ui";

export type Mode = "live" | "live-demo" | "sim";

const THEMES: Record<Theme, string> = { auto: "跟随系统", light: "浅色面板", dark: "石墨机架" };
const NEXT: Record<Theme, Theme> = { auto: "light", light: "dark", dark: "auto" };

function Mark() {
  // 2×3 指示灯阵列，第一列常亮
  return (
    <svg className="mark" viewBox="0 0 22 30" aria-hidden="true">
      {[0, 1, 2].map((r) =>
        [0, 1].map((c) => <rect key={r + "-" + c} x={2 + c * 10} y={2 + r * 10} width="8" height="6" className={c === 0 || r === 1 ? "mark-on" : "mark-off"} />),
      )}
    </svg>
  );
}

function ThemeButton() {
  const now = useStore(theme);
  const text = "配色：" + THEMES[now] + "，点击换成" + THEMES[NEXT[now]];
  return (
    <button type="button" className="btn btn-quiet theme-btn" title={text} aria-label={text} onClick={() => theme.set(NEXT[now])}>
      <svg viewBox="0 0 20 20" aria-hidden="true">
        <circle cx="10" cy="10" r="7" />
        {now === "auto" && <path d="M10 3a7 7 0 0 1 0 14z" />}
        {now === "dark" && <path d="M10 3a7 7 0 0 1 0 14 7 7 0 0 1 0-14z" />}
      </svg>
    </button>
  );
}

function AccountBadge({ s, now, onRenew }: { s: AuthSession; now: number; onRenew: () => void }) {
  const left = s.expires_at ? ts(s.expires_at) - now : NaN;
  const soon = left < 10 * 60000;
  return (
    <span className="tb-v acct">
      <Led tone={!s.authenticated ? "warn" : soon ? "warn" : "ok"} breathe={soon} />
      <b className="mono acct-mail" title={s.user?.email}>{s.user?.email ?? s.expired_email ?? "—"}</b>
      <span className={"num acct-left" + (soon ? " tone-warn" : "")} title={s.expires_at}>
        {Number.isNaN(left) ? "" : left > 0 ? span(left) : "已过期"}
      </span>
      {soon && (
        <button type="button" className="btn btn-quiet acct-renew" onClick={onRenew}>
          续期
        </button>
      )}
    </span>
  );
}

export function TopBar({
  ov, mode, stream, error, onMode, onReconcile, reconciling, session, onCreds, onLogout, onRenew, colabAuth, onReauth,
}: {
  colabAuth: string;
  onReauth: () => void;
  session: AuthSession | null;
  onCreds: () => void;
  onLogout: () => void;
  onRenew: () => void;
  ov?: Overview;
  mode: Mode;
  stream: StreamStatus;
  error: string;
  onMode: (m: "live" | "sim") => void;
  onReconcile: () => void;
  reconciling: boolean;
}) {
  const now = useNow(1000);
  const acc = useRef({ cny: 0, cu: 0, last: Date.now() });
  if (ov) {
    const dt = (now - acc.current.last) / 3600000;
    if (dt > 0 && dt < 0.01) {
      acc.current.cny += ov.burn_rate.cny_per_hour * dt;
      acc.current.cu += ov.burn_rate.colab_cu_per_hour * dt;
    }
  }
  acc.current.last = now;

  const c = ov?.colab;
  const a = ov?.autodl;
  const n = ov?.counts;
  const tripped = !!c?.circuit_breaker_tripped;
  const streamTone = mode === "sim" ? "warn" : error ? "crit" : stream === "open" ? "ok" : "warn";
  const streamText = mode === "sim" ? "本地模拟" : error ? "连接中断" : stream === "open" ? "事件流在线" : stream === "retrying" ? "事件流重连中" : "连接中";

  return (
    <header className="topbar">
      <div className="tb-cell tb-brand">
        <Mark />
        <b>gpufleet</b>
      </div>

      <div className="tb-cell tb-burn" title="当前燃烧率：AutoDL 按元计，Colab 按计算单元计，两者不相加">
        <span className="tb-k">BURN 燃烧率</span>
        <span className="tb-v">
          <b className="num big">{yuan(ov?.burn_rate.cny_per_hour)}</b>
          <small>/h</small>
          <b className="num mid">{ov ? ov.burn_rate.colab_cu_per_hour.toFixed(2) : "—"}</b>
          <small>CU/h</small>
        </span>
        <span className="tb-sub num">
          Σ ¥{acc.current.cny.toFixed(4)} · {acc.current.cu.toFixed(3)} CU
        </span>
      </div>

      <div className="tb-cell" title="可用余额 = (assets − blocked_asset) ÷ 1000，‰ 表示毫元；券 = voucher_balance">
        <span className="tb-k">AUTODL 可用</span>
        <span className="tb-v">
          <b className="num big">{yuan(a?.available_yuan)}</b>
        </span>
        <span className="tb-sub num">
          ({milli(a?.assets_milli_yuan)}−{milli(a?.blocked_milli_yuan)})÷1000 · 券{yuan(a?.voucher_yuan, 0)}
        </span>
      </div>

      <div className="tb-cell" title="Colab 计算单元余额与按当前速率的续航">
        <span className="tb-k">COLAB CU</span>
        <span className="tb-v">
          <b className="num big">{c ? c.balance_cu.toFixed(2) : "—"}</b>
          <small>CU</small>
        </span>
        <span className="tb-sub num">
          ≈ {c ? runway(c.balance_cu, c.rate_cu_per_hr) : "—"} @ {c ? c.rate_cu_per_hr.toFixed(2) : "—"}/h
        </span>
      </div>

      <div className="tb-cell">
        <span className="tb-k">VRAM 在线显存</span>
        <span className="tb-v">
          <b className="num big">{n?.total_vram_gb ?? "—"}</b>
          <small>GB</small>
        </span>
        <span className="tb-sub num">
          节点 {n?.online_nodes ?? "—"}/{n?.total_nodes ?? "—"} · 槽位 {n?.satisfied_slots ?? "—"}/{n?.desired_slots ?? "—"}
        </span>
      </div>

      <div className="tb-cell">
        <span className="tb-k">TAILNET</span>
        <span className="tb-v">
          <Led tone={n && n.tailnet_online > 0 ? "mesh" : "off"} />
          <b className="num big">{n?.tailnet_online ?? "—"}</b>
          <small>在线</small>
        </span>
        <span className="tb-sub" title={ov?.tailscale.channel}>userspace</span>
      </div>

      <div className={"tb-cell tb-shield" + (tripped ? " is-tripped" : "")} title="Colab 只走官方 colab CLI；15 分钟窗口栅格，候选间隔 ≥12s；401/403/412/429 立即硬熔断">
        <span className="tb-k">OFFICIAL 官方通道</span>
        <span className="tb-v">
          <svg className="shield" viewBox="0 0 16 18" aria-hidden="true">
            <path d="M8 1 14 3.5v5c0 4-2.7 6.9-6 8-3.3-1.1-6-4-6-8v-5z" />
          </svg>
          <b className="mono">{c?.channel ?? "colab-cli"}</b>
          <span className={"breaker " + (tripped ? "breaker-open" : "breaker-closed")}>
            <Led tone={tripped ? "crit" : "ok"} />
            {tripped ? "熔断跳闸" : "熔断器闭合"}
          </span>
        </span>
        {colabAuth ? (
          <button type="button" className="btn btn-quiet tb-reauth" onClick={onReauth}>
            <Led tone="warn" breathe /> OAuth {colabAuth} · 重新授权 Colab
          </button>
        ) : (
        <span className="tb-sub num">{tripped ? c?.circuit_breaker_reason || "401/403/412/429" : (c ? c.pacing_grid_sec / 60 : 15) + "m 栅格 · ≥" + (c?.min_probe_gap_sec ?? 12) + "s"}</span>
        )}
      </div>

      <div className="tb-cell tb-account">
        {session?.auth_required ? (
          <AccountBadge s={session} now={now} onRenew={onRenew} />
        ) : (
          <span className="tb-v mono quiet tiny">auth off</span>
        )}
        <span className="tb-acts">
          <button type="button" className="btn btn-quiet" onClick={onCreds}>
            凭据与登录
          </button>
          {session?.auth_required && session.authenticated && (
            <button type="button" className="btn btn-quiet" onClick={onLogout} aria-label="退出登录" title="退出登录">
              退出
            </button>
          )}
        </span>
      </div>

      <div className="tb-cell tb-ctrl">
        <span className="ctrl-row">
        <div className="seg" role="group" aria-label="数据来源">
          <button type="button" aria-pressed={mode !== "sim"} onClick={() => onMode("live")} title="连接 gpufleet serve（/api → 127.0.0.1:8090）">
            LIVE
          </button>
          <button type="button" aria-pressed={mode === "sim"} className="seg-sim" onClick={() => onMode("sim")} title="浏览器内模拟，不发任何请求">
            SIM
          </button>
        </div>
        <button type="button" className="btn btn-solid" onClick={onReconcile} disabled={reconciling} title="POST /api/v1/reconcile：立即执行一轮协调，不等下一个定时 tick">
          {reconciling ? "协调中…" : "立即协调"}
        </button>
        </span>
        <span className="ctrl-row">
        <ThemeButton />
        <span className="tb-stream" title={streamText}>
          <Led tone={streamTone} breathe={stream === "connecting" || stream === "retrying"} label={streamText} />
          {mode === "live-demo" ? "demo" : mode === "sim" ? "sim" : stream}
        </span>
        </span>
      </div>
    </header>
  );
}
