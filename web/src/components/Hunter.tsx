// 02 Colab 猎手：15 分钟窗口栅格、colab new 探测日志、双通道保活心跳。
import { useMemo } from "react";
import type { FleetEvent, FleetNode, Overview, ProvidersAuth, StockResponse } from "../api/types";
import { ago, clock, mmss, span, ts } from "../lib/format";
import { useNow } from "../lib/store";
import { Gauge, Led, SectionHead } from "./ui";

const LS_SEC = 180;
const EXEC_SEC = 900;
// 契约未定义事件 kind 词表：kind 前缀和消息内容任一命中即算探测相关
const PROBE_KINDS = /^(probe|circuit|breaker|orphan|window|assign)/;
const PROBE_MSG = /colab new|colab mcp|create_runtime|\[\?\]|circuit breaker|window #/i;

export function HunterPanel({ ov, nodes, events, stock, providers, onReauth }: { ov?: Overview; nodes: FleetNode[]; events: FleetEvent[]; stock?: StockResponse; providers?: ProvidersAuth; onReauth: () => void }) {
  const now = useNow(250);
  const c = ov?.colab;
  const grid = (c?.pacing_grid_sec ?? 900) * 1000;
  const next = ts(c?.next_window_at);
  const left = Number.isNaN(next) ? NaN : Math.max(0, next - now);
  const elapsed = Number.isNaN(left) ? 0 : Math.max(0, grid - left);
  const tripped = !!c?.circuit_breaker_tripped;
  const gap = c?.min_probe_gap_sec ?? 12;
  const colabAuth = providers?.colab.status ?? c?.auth_status ?? "ok";
  const authBad = colabAuth === "expired" || colabAuth === "awaiting_code" || colabAuth === "error";
  const maxS = c?.max_active_sessions ?? 0;
  const active = c?.active_assignments ?? 0;
  const reserved = c?.reserved_slots ?? 0;

  const log = useMemo(() => {
    const lines = events.filter((e) => e.provider === "colab" && (PROBE_KINDS.test(e.kind) || PROBE_MSG.test(e.message))).slice(-14).reverse();
    return lines;
  }, [events]);

  const colabNodes = nodes.filter((n) => n.provider === "colab" && n.lifecycle_step !== "released" && n.status !== "shutdown");

  return (
    <section className="panel" aria-labelledby="sec-hunter">
      <SectionHead no="02" code="COLAB HUNTER" title="窗口猎手 · 保活" meta={<code>{c?.channel ?? "colab-cli"}</code>} />
      {authBad && (
        <div className="alert-bar" role="alert">
          <Led tone="warn" breathe />
          <b className="mono">oauth2 {colabAuth}</b>
          <span className="mono tiny">{providers?.colab.message}</span>
          <button type="button" className="btn btn-solid" onClick={onReauth}>
            重新授权 Colab
          </button>
        </div>
      )}

      <div className={"window" + (tripped ? " is-tripped" : "")}>
        <div className="win-read">
          <span className="tb-k">NEXT WINDOW 下一窗口</span>
          <b className={"num win-count" + (!tripped && left <= gap * 1000 ? " tone-warn" : "")}>{Number.isNaN(left) ? "--:--" : mmss(left)}</b>
          <span className="mono quiet">
            #{(c?.window_index ?? 0) + 1} @ {clock(c?.next_window_at)} · 当前 #{c?.window_index ?? "—"}
          </span>
        </div>
        <div className="win-ruler" aria-label={"15 分钟窗口已过 " + Math.floor(elapsed / 60000) + " 分钟"}>
          {Array.from({ length: 15 }, (_, i) => {
            const full = elapsed >= (i + 1) * 60000;
            const part = !full && elapsed > i * 60000 ? (elapsed - i * 60000) / 60000 : 0;
            return (
              <span key={i} className={"tick" + (full ? " full" : "")}>
                {part > 0 && <i style={{ height: part * 100 + "%" }} />}
                {i % 5 === 0 && <em className="num">{i}</em>}
              </span>
            );
          })}
        </div>
        <ul className="win-facts mono">
          <li>栅格 {Math.round(grid / 60000)}m · 候选间隔 ≥{gap}s</li>
          <li>COLAB_CLI_ASSIGN_RETRIES=0</li>
          <li className={tripped ? "tone-crit" : ""}>
            <Led tone={tripped ? "crit" : "ok"} /> {tripped ? c?.circuit_breaker_reason || "熔断跳闸" : "熔断器闭合"}
          </li>
          <li title={"并发会话 " + active + "/" + (maxS || "?") + "，为高优槽位预留 " + reserved}>
            {maxS > 0 ? (
              <span className="quota">
                {Array.from({ length: maxS }, (_, i) => (
                  <i key={i} className={i < active ? "on" : i >= maxS - reserved ? "rsv" : ""} />
                ))}
              </span>
            ) : null}
            会话 {active}/{maxS || "—"}
            {reserved > 0 && <span className="quiet"> · 预留 {reserved}</span>}
          </li>
        </ul>
      </div>

      <div className="sub-head">
        <span className="tb-k">PROBE LOG 探测日志</span>
      </div>
      <ol className="probe-log mono">
        {log.length === 0 && (stock?.colab_probes ?? []).map((p) => (
          <li key={p.gpu + p.high_mem} className={p.last_outcome.startsWith("2") ? "pl-ok" : "pl-warn"}>
            <time>{clock(p.last_probe_at)}</time>
            <span className="pl-msg">
              colab new --gpu {p.gpu}
              {p.high_mem ? " --high-mem" : ""} → {p.last_outcome}
            </span>
            <span className="pl-ms">{(p.elapsed_ms / 1000).toFixed(1)}s</span>
          </li>
        ))}
        {log.map((e) => {
          const orphan = e.kind.startsWith("orphan") || e.message.includes("[?]");
          const cls = e.level === "error" ? "pl-crit" : orphan ? "pl-orphan" : e.level === "warn" ? "pl-warn" : e.kind === "probe_ok" ? "pl-ok" : "pl-info";
          const ms = /elapsed=([\d.]+s)/.exec(e.detail)?.[1];
          return (
            <li key={e.id} className={cls} title={e.detail}>
              <time>{clock(e.ts)}</time>
              <span className="pl-msg">
                {orphan && <b className="orphan">[?]</b>}
                {e.kind === "circuit_breaker" && e.level === "error" && <b className="brk">412/429</b>}
                {e.message}
              </span>
              <span className="pl-ms">{ms ?? ""}</span>
            </li>
          );
        })}
      </ol>

      <div className="sub-head">
        <span className="tb-k">KEEPALIVE 双通道保活</span>
        <span className="mono quiet" title="保活器只持有 sessions / ls / exec 白名单，结构上无法 stop">sessions · ls · exec</span>
      </div>
      {colabNodes.length === 0 ? (
        <p className="empty">无会话</p>
      ) : (
        <ul className="ka-list">
          {colabNodes.map((n) => (
            <KeepaliveRow key={n.id} n={n} now={now} />
          ))}
        </ul>
      )}
    </section>
  );
}

export function KeepaliveRow({ n, now, compact }: { n: FleetNode; now: number; compact?: boolean }) {
  const k = n.keepalive;
  const off = !k.enabled || n.status === "starting";
  const lsAge = now - ts(k.last_ls_at);
  const exAge = now - ts(k.last_exec_at);
  const bad = k.consecutive_failures > 0 || n.status === "degraded" || n.status === "lost";
  const tone = n.status === "lost" ? "crit" : bad ? "warn" : off ? "off" : "ok";
  return (
    <li className={"ka" + (compact ? " ka-compact" : "")}>
      {!compact && (
        <div className="ka-head">
          <Led tone={tone} label={k.state} />
          <b className="mono">{n.name}</b>
          <span className={"mono ka-state tone-" + tone}>{n.status === "lost" ? "LOST" : k.state || "—"}</span>
          {k.last_error && <span className="mono tone-warn ka-err">{k.last_error}</span>}
        </div>
      )}
      <Channel label="ls" every={LS_SEC} age={lsAge} at={k.last_ls_at} count={k.ls_ok_count} off={off} bad={bad} />
      <Channel label="exec" every={EXEC_SEC} age={exAge} at={k.last_exec_at} count={k.exec_ok_count} off={off} bad={bad} />
    </li>
  );
}

function Channel({ label, every, age, at, count, off, bad }: { label: string; every: number; age: number; at: string; count: number; off: boolean; bad: boolean }) {
  const frac = Number.isFinite(age) ? age / (every * 1000) : 0;
  const due = Math.max(0, every * 1000 - (Number.isFinite(age) ? age : 0));
  return (
    <div className="ka-ch">
      <Led tone={off ? "off" : bad ? "warn" : "ok"} beat={off ? undefined : at} />
      <span className="mono ka-label">
        colab {label} <span className="quiet">{every / 60}m</span>
      </span>
      <Gauge value={frac} tone={frac > 1.05 ? "crit" : frac > 0.9 ? "warn" : "ink"} label={"colab " + label + " 周期进度"} />
      <span className="mono num ka-due">{off ? "—" : frac >= 1 ? "到期" : span(due)}</span>
      <span className="mono num quiet ka-ok">×{count}</span>
      <span className="mono quiet ka-ago" title={at}>
        {at ? ago(at, Date.now()) : "—"}
      </span>
    </div>
  );
}
