// 04 AutoDL 多区库存雷达：区域 × 型号矩阵，点格子打开开通抽屉。
import { useMemo } from "react";
import type { StockItem, StockResponse } from "../api/types";
import { ago, KNOWN_REGIONS, REGION_CN } from "../lib/format";
import { useNow } from "../lib/store";
import { SectionHead } from "./ui";

export interface ProvisionPrefill {
  provider: "autodl" | "colab";
  region?: string;
  gpu_spec?: string;
  gpu_name?: string;
}

export function StockRadar({
  stock, regions, allRegions, onRegions, onPick, onRefresh,
}: {
  stock?: StockResponse;
  regions: string[];
  allRegions: string[];
  onRegions: (r: string[]) => void;
  onPick: (p: ProvisionPrefill) => void;
  onRefresh: () => void;
}) {
  const now = useNow(5000);
  const items = stock?.autodl_stock ?? [];
  const cols = useMemo(() => {
    const set = new Set(items.map((s) => s.region));
    return [...set].sort((a, b) => order(a) - order(b));
  }, [items]);
  const rows = useMemo(() => {
    const m = new Map<string, { name: string; spec: string }>();
    items.forEach((s) => m.set(s.gpu_model, { name: s.gpu_model, spec: s.spec_uuid_hint }));
    return [...m.values()];
  }, [items]);
  const cell = (region: string, name: string): StockItem | undefined => items.find((s) => s.region === region && s.gpu_model === name);
  const toggle = (r: string) => {
    const base = regions.length ? regions : allRegions;
    const next = base.includes(r) ? base.filter((x) => x !== r) : [...base, r];
    onRegions(next.length === allRegions.length || next.length === 0 ? [] : next);
  };

  return (
    <section className="panel" aria-labelledby="sec-stock">
      <SectionHead
        no="04"
        code="STOCK RADAR"
        title="AutoDL 多区库存"
        meta={
          <>
            <code>GET /api/v1/pools/stock{regions.length ? "?regions=" + regions.join(",") : ""}</code> · {stock ? ago(stock.checked_at, now) : "—"}
          </>
        }
      >
        <button type="button" className="btn" onClick={onRefresh}>
          重扫
        </button>
        <button type="button" className="btn btn-solid" onClick={() => onPick({ provider: "autodl" })}>
          手动开通…
        </button>
      </SectionHead>

      <div className="chips" role="group" aria-label="扫描区域">
        {allRegions.map((r) => {
          const on = regions.length === 0 || regions.includes(r);
          return (
            <button key={r} type="button" className="chip" aria-pressed={on} onClick={() => toggle(r)}>
              {r}
            </button>
          );
        })}
      </div>

      {items.length === 0 ? (
        <p className="empty">{stock ? "无库存" : "扫描中…"}</p>
      ) : (
        <div className="radar-wrap">
          <table className="radar">
            <thead>
              <tr>
                <th scope="col" className="radar-corner" title="库存与 ESD 用展示名 gpu_name_set，开通容器实例 Pro 用规格号 gpu_spec_uuid，两套不可混传；空闲/总数按单卡口径">
                  <span className="tb-k">gpu_name_set</span>
                  <span className="tb-k">→ gpu_spec_uuid</span>
                </th>
                {cols.map((r) => (
                  <th key={r} scope="col">
                    <span className="mono">{r}</span>
                    <small>{REGION_CN[r] ?? " "}</small>
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {rows.map((g) => (
                <tr key={g.name}>
                  <th scope="row">
                    <b>{g.name}</b>
                    <span className="mono spec">{g.spec}</span>
                  </th>
                  {cols.map((r) => {
                    const s = cell(r, g.name);
                    if (!s) return <td key={r} className="rc rc-na" aria-label="该区无此型号">·</td>;
                    const ratio = s.total_gpus ? s.idle_gpus / s.total_gpus : 0;
                    const level = s.idle_gpus === 0 ? 0 : Math.min(4, 1 + Math.floor(ratio * 12));
                    return (
                      <td key={r} className={"rc rc-" + level}>
                        <button
                          type="button"
                          onClick={() => onPick({ provider: "autodl", region: r, gpu_spec: s.spec_uuid_hint, gpu_name: s.gpu_model })}
                          title={"开通 " + s.gpu_model + "（" + s.spec_uuid_hint + "）@ " + r + "；空闲 " + s.idle_gpus + " / 总数 " + s.total_gpus}
                        >
                          <b className="num">{s.idle_gpus}</b>
                          <span className="num">/{s.total_gpus}</span>
                        </button>
                      </td>
                    );
                  })}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <ul className="legend mono">
        <li>
          <i className="rc-sw rc-0" /> 0 空闲
        </li>
        <li>
          <i className="rc-sw rc-1" />
          <i className="rc-sw rc-2" />
          <i className="rc-sw rc-3" />
          <i className="rc-sw rc-4" /> 空闲占比
        </li>
      </ul>
    </section>
  );
}

function order(r: string) {
  const i = KNOWN_REGIONS.indexOf(r);
  return i < 0 ? 99 : i;
}
