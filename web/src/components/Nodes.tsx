// 03 节点名册：可排序的密表，点行打开检视器。
import { useMemo, useState } from "react";
import type { FleetNode, TailscaleDevice } from "../api/types";
import { ago, price, span, ts } from "../lib/format";
import { useNow } from "../lib/store";
import { Led, NodeStatusLed, Plate, SectionHead, STATUS_CN } from "./ui";

type Key = "status" | "name" | "provider" | "slot" | "gpu" | "vram" | "region" | "cost" | "keepalive" | "tailnet" | "age";
const COLS: { k: Key; label: string; num?: boolean }[] = [
  { k: "status", label: "状态" },
  { k: "name", label: "名称" },
  { k: "provider", label: "来源" },
  { k: "slot", label: "槽位 / 角色" },
  { k: "gpu", label: "GPU" },
  { k: "vram", label: "显存", num: true },
  { k: "region", label: "区域" },
  { k: "cost", label: "单价", num: true },
  { k: "keepalive", label: "保活" },
  { k: "tailnet", label: "Tailnet" },
  { k: "age", label: "运行", num: true },
];
const STATUS_ORDER = ["lost", "degraded", "starting", "shutting_down", "running", "shutdown"];

function sortVal(n: FleetNode, k: Key): string | number {
  switch (k) {
    case "status":
      return STATUS_ORDER.indexOf(n.status);
    case "name":
      return n.name;
    case "provider":
      return n.provider;
    case "slot":
      return n.slot_id + n.role;
    case "gpu":
      return n.gpu_model;
    case "vram":
      return n.vram_gb * n.gpu_count;
    case "region":
      return n.region;
    case "cost":
      return n.currency === "CU" ? n.cost_per_hour / 10 : n.cost_per_hour; // 只为排序粗略对齐量级
    case "keepalive":
      return n.keepalive.enabled ? n.keepalive.consecutive_failures : 99;
    case "tailnet":
      return n.tailscale.online ? 0 : 1;
    case "age":
      return -ts(n.created_at);
  }
}

export function NodesPanel({ nodes, devices, selected, onSelect, onProvision }: { nodes: FleetNode[]; devices: TailscaleDevice[]; selected: string | null; onSelect: (id: string) => void; onProvision: () => void }) {
  const now = useNow(1000);
  const [sort, setSort] = useState<{ k: Key; dir: 1 | -1 }>({ k: "status", dir: 1 });
  const [filter, setFilter] = useState<"all" | "colab" | "autodl">("all");
  const rows = useMemo(() => {
    const r = nodes.filter((n) => filter === "all" || n.provider === filter);
    return r.sort((a, b) => {
      const x = sortVal(a, sort.k);
      const y = sortVal(b, sort.k);
      const c = typeof x === "number" && typeof y === "number" ? x - y : String(x).localeCompare(String(y));
      return c * sort.dir || a.name.localeCompare(b.name);
    });
  }, [nodes, sort, filter]);
  const devIps = new Set(devices.filter((d) => d.online).map((d) => d.ip));

  return (
    <section className="panel" aria-labelledby="sec-nodes">
      <SectionHead
        no="03"
        code="ROSTER"
        title="节点名册 · Tailnet"
        meta={
          <>
            <code>GET /api/v1/nodes</code> · <code>GET /api/v1/tailscale/devices</code>
          </>
        }
      >
        <div className="seg" role="group" aria-label="来源过滤">
          {(["all", "colab", "autodl"] as const).map((f) => (
            <button key={f} type="button" aria-pressed={filter === f} onClick={() => setFilter(f)}>
              {f === "all" ? "全部 " + nodes.length : f === "colab" ? "Colab" : "AutoDL"}
            </button>
          ))}
        </div>
        <button type="button" className="btn btn-solid" onClick={onProvision}>
          开通节点…
        </button>
      </SectionHead>
      <div className="table-wrap">
        <table className="roster">
          <thead>
            <tr>
              {COLS.map((c) => (
                <th key={c.k} scope="col" className={c.num ? "r" : undefined} aria-sort={sort.k === c.k ? (sort.dir === 1 ? "ascending" : "descending") : "none"}>
                  <button type="button" onClick={() => setSort((s) => ({ k: c.k, dir: s.k === c.k ? (s.dir === 1 ? -1 : 1) : 1 }))}>
                    {c.label}
                    <i className="sort">{sort.k === c.k ? (sort.dir === 1 ? "▲" : "▼") : ""}</i>
                  </button>
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {rows.length === 0 && (
              <tr>
                <td colSpan={COLS.length} className="empty-row">
                  无节点
                </td>
              </tr>
            )}
            {rows.map((n) => {
              const released = n.lifecycle_step === "released";
              const k = n.keepalive;
              const kTone = !k.enabled ? "off" : n.status === "lost" ? "crit" : k.consecutive_failures > 0 || n.status === "degraded" ? "warn" : n.status === "running" ? "ok" : "off";
              const tsOnline = n.tailscale.online && (devices.length === 0 || devIps.has(n.tailscale.ip));
              return (
                <tr
                  key={n.id}
                  className={(selected === n.id ? "is-sel " : "") + (released ? "is-released" : "")}
                  tabIndex={0}
                  onClick={() => onSelect(n.id)}
                  onKeyDown={(e) => {
                    if (e.key === "Enter" || e.key === " ") {
                      e.preventDefault();
                      onSelect(n.id);
                    }
                  }}
                  aria-label={"打开节点 " + n.name}
                >
                  <td className="nowrap">
                    <NodeStatusLed n={n} /> <span className="st">{released ? "已释放" : STATUS_CN[n.status] ?? n.status}</span>
                    {n.lifecycle_step && !released && <span className="mono step-chip">{n.lifecycle_step}</span>}
                  </td>
                  <td>
                    <b className="mono">{n.name}</b>
                    <div className="mono quiet tiny">{n.provider_id}</div>
                  </td>
                  <td>
                    <Plate p={n.provider} />
                  </td>
                  <td className="mono">
                    {n.slot_id || <span className="quiet">手动</span>}
                    <div className="quiet tiny">{n.role}</div>
                  </td>
                  <td>
                    {n.gpu_model}
                    {n.gpu_count > 1 && <span className="mono"> ×{n.gpu_count}</span>}
                    <div className="mono quiet tiny">{n.machine_shape}</div>
                  </td>
                  <td className="r num">{n.vram_gb * n.gpu_count} GB</td>
                  <td className="mono">{n.region}</td>
                  <td className="r num">{price(n.cost_per_hour, n.currency)}</td>
                  <td className="nowrap mono">
                    <Led tone={kTone} beat={k.enabled ? k.last_ls_at : undefined} />{" "}
                    {k.enabled ? (
                      <>
                        {k.state} <span className="quiet">ls {ago(k.last_ls_at, now)}</span>
                      </>
                    ) : (
                      <span className="quiet">不适用</span>
                    )}
                  </td>
                  <td className="nowrap mono">
                    {n.tailscale.enabled ? (
                      <>
                        <Led tone={tsOnline ? "mesh" : "off"} /> <span className={tsOnline ? "tone-mesh" : "quiet"}>{n.tailscale.ip || "加入中…"}</span>
                        <div className="quiet tiny">{n.tailscale.relay || "—"}</div>
                      </>
                    ) : (
                      <span className="quiet">未启用</span>
                    )}
                  </td>
                  <td className="r num">{span(now - ts(n.created_at))}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </section>
  );
}
