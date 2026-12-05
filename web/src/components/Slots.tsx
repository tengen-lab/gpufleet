// 01 槽位瀑布：每个期望槽位的有序回退链，以及编辑抽屉（PUT /api/v1/slots）。
import { useEffect, useMemo, useState } from "react";
import type { Candidate, FleetNode, Slot, StockResponse } from "../api/types";
import { ago, COLAB_GPUS, KNOWN_REGIONS } from "../lib/format";
import { candKey, nodeMatches, probeFor, specName, stockFor } from "../lib/match";
import { useNow } from "../lib/store";
import { Drawer, Led, Plate, SectionHead, type Tone } from "./ui";

const STATE_CN: Record<string, string> = { hunting: "搜寻中", satisfied: "已满足", blocked: "被熔断阻塞", paused: "暂停", degraded: "降级" };

const isSatisfied = (s: Slot) => s.target_count > 0 && s.assigned_node_ids.length >= s.target_count;

function slotTone(s: Slot): Tone {
  if (isSatisfied(s)) return "ok";
  if (s.state === "blocked") return "crit";
  return "warn";
}

export function SlotsPanel({ slots, nodes, stock, onEdit, breaker }: { slots: Slot[]; nodes: FleetNode[]; stock?: StockResponse; onEdit: () => void; breaker: boolean }) {
  const now = useNow(1000);
  return (
    <section className="panel" aria-labelledby="sec-slots">
      <SectionHead no="01" code="SLOTS" title="期望槽位 · 回退瀑布" meta={<code>GET /api/v1/slots</code>}>
        <button type="button" className="btn" onClick={onEdit}>
          编辑槽位
        </button>
      </SectionHead>
      {slots.length === 0 ? (
        <p className="empty">无槽位</p>
      ) : (
        <ol className="slots">
          {[...slots].sort((a, b) => (b.priority ?? 0) - (a.priority ?? 0)).map((s) => (
            <SlotRow key={s.id} s={s} nodes={nodes} stock={stock} now={now} breaker={breaker} />
          ))}
        </ol>
      )}
    </section>
  );
}

function SlotRow({ s, nodes, stock, now, breaker }: { s: Slot; nodes: FleetNode[]; stock?: StockResponse; now: number; breaker: boolean }) {
  const assigned = s.assigned_node_ids.map((id) => nodes.find((n) => n.id === id)).filter((n): n is FleetNode => !!n);
  // 每个候选档位命中的节点
  const hits = s.candidates.map((c) => assigned.filter((n) => nodeMatches(c, n, stock?.autodl_stock)));
  const have = s.assigned_node_ids.length;
  const firstHit = hits.findIndex((h) => h.length > 0);
  const hunting = !isSatisfied(s);
  return (
    <li className={"slot slot-" + s.state}>
      <div className="slot-head">
        <Led tone={slotTone(s)} breathe={hunting && s.state !== "blocked"} label={STATE_CN[s.state] ?? s.state} />
        {s.priority != null && (
          <span className="prio num" title="priority：数字越大越先评估">
            P{s.priority}
          </span>
        )}
        <b className="mono">{s.id}</b>
        <span className="slot-role">{s.role}</span>
        <span className="slot-count num" title="已分配 / 目标">
          {Array.from({ length: Math.max(s.target_count, have) }, (_, i) => (
            <i key={i} className={i < have ? "pip on" : "pip"} />
          ))}
          {have}/{s.target_count}
        </span>
        <span className={"slot-state tone-" + slotTone(s)}>{STATE_CN[s.state] ?? s.state}</span>
        <span className="slot-flags">
          <span className={s.join_tailscale ? "flag on" : "flag"} title="开通后自动加入 tailnet">TS</span>
          <span className={s.keepalive_enabled ? "flag on" : "flag"} title="Colab 双通道保活">KA</span>
          <span className={s.reserve_colab_quota ? "flag on flag-rsv" : "flag"} title="reserve_colab_quota：预留 Colab 并发名额">RSV</span>
        </span>
      </div>
      <ol className="chain" aria-label={s.id + " 回退链"}>
        {s.candidates.map((c, i) => {
          const hit = hits[i];
          const probe = probeFor(c, stock?.colab_probes);
          const st = stockFor(c, stock?.autodl_stock);
          const name = c.provider === "autodl" ? specName(c.gpu, stock?.autodl_stock) : undefined;
          const blocked = c.provider === "colab" && breaker;
          const failed = probe && !probe.last_outcome.startsWith("2");
          const cls = ["cand", hit.length ? "is-hit" : "", blocked ? "is-blocked" : "", hunting && !hit.length && failed ? "is-miss" : "", i === firstHit ? "is-primary" : ""].join(" ");
          return (
            <li key={candKey(c) + i} className={cls}>
              <span className="cand-no num">{i + 1}</span>
              <div className="cand-main">
                <Plate p={c.provider} />
                <b className="mono">{c.gpu}</b>
                {c.provider === "colab" && c.high_mem && <span className="tag">HIGH-MEM</span>}
                {c.provider === "autodl" && (
                  <span className="mono quiet">
                    @{c.region} ≤ ¥{(c.max_price_yuan ?? 0).toFixed(2)}/h
                  </span>
                )}
              </div>
              <div className="cand-sub mono">
                {c.provider === "autodl" && <span title="库存展示名 gpu_name_set">{name ?? "—"}</span>}
                {c.provider === "autodl" && st && (
                  <span className={st.idle_gpus === 0 ? "tone-crit" : ""}>
                    空闲 {st.idle_gpus}/{st.total_gpus}
                  </span>
                )}
                {c.provider === "autodl" && !st && <span className="quiet">—</span>}
                {blocked && <span className="tone-crit">熔断</span>}
                {!blocked && probe && (
                  <span className={failed ? "tone-warn" : "tone-ok"} title={"上次探测 " + probe.last_probe_at}>
                    {probe.last_outcome.split(" ")[0]} · {(probe.elapsed_ms / 1000).toFixed(1)}s · {ago(probe.last_probe_at, now)}
                  </span>
                )}
                {!blocked && c.provider === "colab" && !probe && <span className="quiet">—</span>}
              </div>
              {hit.length > 0 && (
                <div className="cand-hit mono">
                  ▲ {hit.map((n) => n.name).join(", ")}
                </div>
              )}
            </li>
          );
        })}
      </ol>
      <div className="slot-foot mono">
        <span>上次尝试 {ago(s.last_attempt_at, now)}</span>
        {s.last_error && <span className="tone-warn">· {s.last_error}</span>}
      </div>
    </li>
  );
}

// ------------------------------------------------------------------ 编辑抽屉

function blankSlot(n: number): Slot {
  return {
    id: "slot-new-" + n, role: "worker", target_count: 1, priority: 0, reserve_colab_quota: false, candidates: [{ provider: "colab", gpu: "T4", high_mem: false }],
    join_tailscale: true, keepalive_enabled: true, assigned_node_ids: [], state: "hunting", last_attempt_at: "", last_error: "",
  };
}

export function SlotEditor({ open, slots, stock, onClose, onSave }: { open: boolean; slots: Slot[]; stock?: StockResponse; onClose: () => void; onSave: (s: Slot[]) => Promise<void> }) {
  const [draft, setDraft] = useState<Slot[]>([]);
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    if (open) {
      setDraft(structuredClone(slots));
      setErr("");
    }
    // 只在打开时取一次快照，编辑过程中不被轮询覆盖
  }, [open]); // eslint-disable-line react-hooks/exhaustive-deps

  const specs = useMemo(() => {
    const m = new Map<string, string>();
    stock?.autodl_stock.forEach((s) => m.set(s.spec_uuid_hint, s.gpu_model));
    return [...m.entries()];
  }, [stock]);
  const regions = useMemo(() => {
    const set = new Set(stock?.autodl_stock.map((s) => s.region));
    KNOWN_REGIONS.forEach((r) => set.add(r));
    return [...set];
  }, [stock]);

  const upd = (i: number, f: (s: Slot) => Slot) => setDraft((d) => d.map((s, j) => (j === i ? f(structuredClone(s)) : s)));
  const updC = (i: number, k: number, patch: Partial<Candidate>) =>
    upd(i, (s) => {
      s.candidates[k] = { ...s.candidates[k], ...patch };
      return s;
    });

  const save = async () => {
    setBusy(true);
    setErr("");
    try {
      // 只提交声明式字段；运行时字段由后端维护
      await onSave(draft.map((s) => ({ ...s, candidates: s.candidates.map(cleanCand) })));
      onClose();
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Drawer open={open} onClose={onClose} wide title="编辑期望槽位" sub={<code>PUT /api/v1/slots</code>}>
      <datalist id="spec-list">
        {specs.map(([spec, name]) => (
          <option key={spec} value={spec}>
            {name}
          </option>
        ))}
      </datalist>
      <div className="editor">
        {draft.map((s, i) => (
          <fieldset key={i} className="ed-slot">
            <div className="ed-row">
              <label>
                <span>ID</span>
                <input className="mono" value={s.id} onChange={(e) => upd(i, (x) => ({ ...x, id: e.target.value.trim() }))} />
              </label>
              <label>
                <span>角色 role</span>
                <input className="mono" value={s.role} onChange={(e) => upd(i, (x) => ({ ...x, role: e.target.value }))} />
              </label>
              <label className="ed-prio">
                <span>priority</span>
                <input type="number" className="mono" step={10} value={s.priority ?? 0} onChange={(e) => upd(i, (x) => ({ ...x, priority: Number(e.target.value) }))} />
              </label>
              <div className="ed-count">
                <span>目标数</span>
                <div className="stepper">
                  <button type="button" className="btn" aria-label="减少目标数" onClick={() => upd(i, (x) => ({ ...x, target_count: Math.max(0, x.target_count - 1) }))}>
                    −
                  </button>
                  <output className="num">{s.target_count}</output>
                  <button type="button" className="btn" aria-label="增加目标数" onClick={() => upd(i, (x) => ({ ...x, target_count: Math.min(8, x.target_count + 1) }))}>
                    +
                  </button>
                </div>
              </div>
              <label className="chk">
                <input type="checkbox" checked={s.join_tailscale} onChange={(e) => upd(i, (x) => ({ ...x, join_tailscale: e.target.checked }))} />
                加入 tailnet
              </label>
              <label className="chk">
                <input type="checkbox" checked={s.keepalive_enabled} onChange={(e) => upd(i, (x) => ({ ...x, keepalive_enabled: e.target.checked }))} />
                Colab 保活
              </label>
              <label className="chk">
                <input type="checkbox" checked={!!s.reserve_colab_quota} onChange={(e) => upd(i, (x) => ({ ...x, reserve_colab_quota: e.target.checked }))} />
                预留 Colab 名额
              </label>
              <button type="button" className="btn btn-danger-quiet" onClick={() => setDraft((d) => d.filter((_, j) => j !== i))}>
                删除槽位
              </button>
            </div>
            <ol className="ed-cands">
              {s.candidates.map((c, k) => (
                <li key={k} className="ed-cand">
                  <span className="cand-no num">{k + 1}</span>
                  <select
                    aria-label="平台"
                    value={c.provider}
                    onChange={(e) =>
                      updC(i, k, e.target.value === "colab" ? { provider: "colab", gpu: "T4", high_mem: false, region: undefined, max_price_yuan: undefined } : { provider: "autodl", gpu: specs[0]?.[0] ?? "v-48g", region: "westDC2", max_price_yuan: 2.8, high_mem: undefined })
                    }
                  >
                    <option value="colab">Colab</option>
                    <option value="autodl">AutoDL</option>
                  </select>
                  {c.provider === "colab" ? (
                    <>
                      <select aria-label="Colab GPU" value={c.gpu} onChange={(e) => updC(i, k, { gpu: e.target.value })}>
                        {COLAB_GPUS.map((g) => (
                          <option key={g}>{g}</option>
                        ))}
                      </select>
                      <label className="chk">
                        <input type="checkbox" checked={!!c.high_mem} onChange={(e) => updC(i, k, { high_mem: e.target.checked })} />
                        --high-mem
                      </label>
                    </>
                  ) : (
                    <>
                      <input aria-label="gpu_spec_uuid" className="mono w-spec" list="spec-list" value={c.gpu} onChange={(e) => updC(i, k, { gpu: e.target.value.trim() })} />
                      <span className="mono quiet w-name" title="库存展示名 gpu_name_set">
                        {specName(c.gpu, stock?.autodl_stock) ?? (stock?.autodl_stock.some((x) => x.gpu_model === c.gpu) ? "⚠ 展示名" : "?")}
                      </span>
                      <select aria-label="区域" value={c.region ?? ""} onChange={(e) => updC(i, k, { region: e.target.value })}>
                        {regions.map((r) => (
                          <option key={r}>{r}</option>
                        ))}
                      </select>
                      <label className="price">
                        ≤ ¥
                        <input aria-label="价格上限 元/小时" type="number" min={0} step={0.05} className="mono" value={c.max_price_yuan ?? ""} onChange={(e) => updC(i, k, { max_price_yuan: Number(e.target.value) })} />
                        /h
                      </label>
                    </>
                  )}
                  <span className="ed-move">
                    <button type="button" className="btn btn-quiet" aria-label="上移" disabled={k === 0} onClick={() => upd(i, (x) => ({ ...x, candidates: swap(x.candidates, k, k - 1) }))}>
                      ↑
                    </button>
                    <button type="button" className="btn btn-quiet" aria-label="下移" disabled={k === s.candidates.length - 1} onClick={() => upd(i, (x) => ({ ...x, candidates: swap(x.candidates, k, k + 1) }))}>
                      ↓
                    </button>
                    <button type="button" className="btn btn-quiet" aria-label="删除档位" disabled={s.candidates.length === 1} onClick={() => upd(i, (x) => ({ ...x, candidates: x.candidates.filter((_, j) => j !== k) }))}>
                      ✕
                    </button>
                  </span>
                </li>
              ))}
            </ol>
            <div className="ed-add">
              <button type="button" className="btn btn-quiet" onClick={() => upd(i, (x) => ({ ...x, candidates: [...x.candidates, { provider: "colab", gpu: "T4", high_mem: false }] }))}>
                + Colab 档位
              </button>
              <button type="button" className="btn btn-quiet" onClick={() => upd(i, (x) => ({ ...x, candidates: [...x.candidates, { provider: "autodl", gpu: specs[0]?.[0] ?? "v-48g", region: "westDC2", max_price_yuan: 2.8 }] }))}>
                + AutoDL 档位
              </button>
            </div>
          </fieldset>
        ))}
      </div>
      <div className="drawer-actions">
        <button type="button" className="btn" onClick={() => setDraft((d) => [...d, blankSlot(d.length + 1)])}>
          + 新槽位
        </button>
        <span className="grow" />
        {err && <span className="tone-crit mono err">{err}</span>}
        <button type="button" className="btn" onClick={onClose}>
          取消
        </button>
        <button type="button" className="btn btn-solid" disabled={busy} onClick={save}>
          {busy ? "保存中…" : "保存（PUT）"}
        </button>
      </div>
    </Drawer>
  );
}

function swap<T>(xs: T[], a: number, b: number) {
  const r = xs.slice();
  [r[a], r[b]] = [r[b], r[a]];
  return r;
}

function cleanCand(c: Candidate): Candidate {
  return c.provider === "colab" ? { provider: "colab", gpu: c.gpu, high_mem: !!c.high_mem } : { provider: "autodl", gpu: c.gpu, region: c.region, max_price_yuan: c.max_price_yuan };
}
