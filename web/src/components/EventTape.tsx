// 05 事件纸带：GET /api/v1/events/recent 打底，EventSource('/api/v1/events') 的 fleet_event 续写。
import { useMemo, useState } from "react";
import type { FleetEvent, StreamStatus } from "../api/types";
import { clock } from "../lib/format";
import { Led, Plate, SectionHead } from "./ui";

type Filter = "all" | "colab" | "autodl" | "tailscale" | "alert";
const FILTERS: { k: Filter; label: string }[] = [
  { k: "all", label: "全部" },
  { k: "colab", label: "colab" },
  { k: "autodl", label: "autodl" },
  { k: "tailscale", label: "tailscale" },
  { k: "alert", label: "警告/错误" },
];

function match(e: FleetEvent, f: Filter) {
  if (f === "all") return true;
  if (f === "alert") return e.level === "warn" || e.level === "error";
  return e.provider === f;
}

export function EventTape({ events, stream, live }: { events: FleetEvent[]; stream: StreamStatus; live: boolean }) {
  const [f, setF] = useState<Filter>("all");
  const [frozenAt, setFrozenAt] = useState<number | null>(null);
  const [debug, setDebug] = useState(false);
  const lastId = events.length ? events[events.length - 1].id : 0;
  const shown = useMemo(
    () => events.filter((e) => (frozenAt == null || e.id <= frozenAt) && match(e, f) && (debug || e.level !== "debug")).slice(-200).reverse(),
    [events, f, frozenAt, debug],
  );
  const pending = frozenAt == null ? 0 : events.filter((e) => e.id > frozenAt && match(e, f)).length;
  const counts = useMemo(() => {
    const c: Record<Filter, number> = { all: 0, colab: 0, autodl: 0, tailscale: 0, alert: 0 };
    events.forEach((e) => FILTERS.forEach(({ k }) => match(e, k) && (c[k] += 1)));
    return c;
  }, [events]);

  return (
    <section className="panel panel-tape" aria-labelledby="sec-tape">
      <SectionHead
        no="05"
        code="EVENT TAPE"
        title="事件纸带"
        meta={
          <>
            <Led tone={!live ? "warn" : stream === "open" ? "ok" : stream === "closed" ? "crit" : "warn"} breathe={stream !== "open"} />{" "}
            <code>{live ? "SSE /api/v1/events · " + stream : "模拟事件源"}</code>
          </>
        }
      />
      <div className="tape-tools">
        <div className="seg" role="group" aria-label="事件过滤">
          {FILTERS.map((x) => (
            <button key={x.k} type="button" aria-pressed={f === x.k} onClick={() => setF(x.k)}>
              {x.label} <span className="num quiet">{counts[x.k]}</span>
            </button>
          ))}
        </div>
        <label className="chk">
          <input type="checkbox" checked={debug} onChange={(e) => setDebug(e.target.checked)} />
          debug
        </label>
        <button type="button" className="btn" aria-pressed={frozenAt != null} onClick={() => setFrozenAt(frozenAt == null ? lastId : null)}>
          {frozenAt == null ? "暂停" : "继续" + (pending ? " · +" + pending : "")}
        </button>
      </div>
      <ol className="tape mono" aria-live={frozenAt == null ? "polite" : "off"} aria-relevant="additions">
        {shown.length === 0 && <li className="tape-empty">没有符合条件的事件。</li>}
        {shown.map((e) => (
          <li key={e.id} className={"ev ev-" + e.level}>
            <time dateTime={e.ts}>{clock(e.ts)}</time>
            <Led tone={e.level === "error" ? "crit" : e.level === "warn" ? "warn" : e.level === "debug" ? "off" : "ok"} />
            <Plate p={e.provider} />
            <span className="ev-kind">{e.kind}</span>
            <span className="ev-msg">
              {e.message}
              {e.detail && <span className="ev-detail"> {e.detail}</span>}
            </span>
          </li>
        ))}
      </ol>
    </section>
  );
}
