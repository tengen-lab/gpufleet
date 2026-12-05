// 开通抽屉：POST /api/v1/nodes/provision，右侧实时预览 tailscale 引导脚本（POST /api/v1/tailscale/bootstrap-preview）。
import { useEffect, useMemo, useState } from "react";
import type { BootstrapPreview, FleetApi, FleetNode, ProvisionRequest, StockResponse } from "../api/types";
import { COLAB_GPUS, KNOWN_REGIONS, REGION_CN } from "../lib/format";
import { specName } from "../lib/match";
import { CopyButton, Drawer } from "./ui";
import type { ProvisionPrefill } from "./Stock";

/** 契约没有镜像列表接口：给常用预设，也允许直接填 image_uuid。 */
const IMAGE_PRESETS = [
  { uuid: "base-image-l2t43iu6uk", label: "基础镜像 · PyTorch / CUDA 12.x（契约示例）" },
  { uuid: "", label: "不指定（使用账号默认）" },
];

export function ProvisionDrawer({
  open, prefill, api, stock, onClose, onDone,
}: {
  open: boolean;
  prefill: ProvisionPrefill | null;
  api: FleetApi | null;
  stock?: StockResponse;
  onClose: () => void;
  onDone: (n: FleetNode, script: string) => void;
}) {
  const [f, setF] = useState<ProvisionRequest>(() => initial(null));
  const [tags, setTags] = useState("tag:homelab");
  const [ports, setPorts] = useState({ socks5: 1055, http: 1056 });
  const [preview, setPreview] = useState<BootstrapPreview | null>(null);
  const [tab, setTab] = useState<"shell" | "python">("shell");
  const [pvErr, setPvErr] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const [customImage, setCustomImage] = useState(false);

  useEffect(() => {
    if (!open) return;
    setF(initial(prefill));
    setErr("");
    setCustomImage(false);
    setTab(prefill?.provider === "colab" ? "python" : "shell");
  }, [open, prefill]);

  const tagList = useMemo(() => tags.split(/[\s,]+/).filter(Boolean), [tags]);
  const hostname = "gpufleet-" + (f.name || "node");

  // 实时预览：表单变化 300ms 后请求一次
  useEffect(() => {
    if (!open || !api || !f.join_tailscale) return;
    let live = true;
    const t = setTimeout(async () => {
      try {
        const p = await api.bootstrapPreview({ hostname, provider: f.provider, tags: tagList, socks5_port: ports.socks5, http_proxy_port: ports.http });
        if (live) {
          setPreview(p);
          setPvErr("");
        }
      } catch (e) {
        if (live) setPvErr(e instanceof Error ? e.message : String(e));
      }
    }, 300);
    return () => {
      live = false;
      clearTimeout(t);
    };
  }, [open, api, hostname, f.provider, f.join_tailscale, tagList, ports]);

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
  const st = stock?.autodl_stock.find((s) => s.region === f.region && s.spec_uuid_hint === f.gpu_spec);
  const name = f.provider === "autodl" ? specName(f.gpu_spec, stock?.autodl_stock) : undefined;
  const looksLikeDisplayName = f.provider === "autodl" && !name && !!stock?.autodl_stock.some((s) => s.gpu_model === f.gpu_spec);
  const set = <K extends keyof ProvisionRequest>(k: K, v: ProvisionRequest[K]) => setF((x) => ({ ...x, [k]: v }));

  const submit = async (e: { preventDefault(): void }) => {
    e.preventDefault();
    if (!api) return;
    setBusy(true);
    setErr("");
    try {
      const req: ProvisionRequest = { ...f, name: f.name.trim(), tailscale_tags: f.join_tailscale ? tagList : [], region: f.provider === "colab" ? "" : f.region };
      const res = await api.provision(req);
      onDone(res.node, res.bootstrap_script);
    } catch (e2) {
      setErr(e2 instanceof Error ? e2.message : String(e2));
    } finally {
      setBusy(false);
    }
  };

  const script = tab === "shell" ? preview?.shell_script : preview?.colab_python;

  return (
    <Drawer open={open} onClose={onClose} wide title="开通节点" sub={<code>POST /api/v1/nodes/provision</code>}>
      <form className="prov" onSubmit={submit}>
        <div className="prov-form">
          <div className="seg seg-wide" role="group" aria-label="平台">
            <button type="button" aria-pressed={f.provider === "autodl"} onClick={() => setF((x) => ({ ...x, provider: "autodl", gpu_spec: specs[0]?.[0] ?? "v-48g" }))}>
              AutoDL 容器实例 Pro
            </button>
            <button type="button" aria-pressed={f.provider === "colab"} onClick={() => setF((x) => ({ ...x, provider: "colab", gpu_spec: "T4" }))}>
              Colab（colab new）
            </button>
          </div>

          <div className="grid2">
            <label>
              <span>名称 name</span>
              <input className="mono" required value={f.name} onChange={(e) => set("name", e.target.value)} />
            </label>
            <label>
              <span>角色 role</span>
              <input className="mono" value={f.role} onChange={(e) => set("role", e.target.value)} />
            </label>
          </div>

          {f.provider === "autodl" ? (
            <>
              <div className="grid2">
                <label>
                  <span>规格号 gpu_spec_uuid</span>
                  <input className="mono" list="prov-spec" required value={f.gpu_spec} onChange={(e) => set("gpu_spec", e.target.value.trim())} />
                  <datalist id="prov-spec">
                    {specs.map(([s, n]) => (
                      <option key={s} value={s}>
                        {n}
                      </option>
                    ))}
                  </datalist>
                </label>
                <label>
                  <span>区域 data_center</span>
                  <select value={f.region} onChange={(e) => set("region", e.target.value)}>
                    {regions.map((r) => (
                      <option key={r} value={r}>
                        {r}
                        {REGION_CN[r] ? " · " + REGION_CN[r] : ""}
                      </option>
                    ))}
                  </select>
                </label>
              </div>
              <p className={"idmap mono" + (looksLikeDisplayName ? " tone-crit" : "")}>
                {looksLikeDisplayName
                  ? "⚠ " + f.gpu_spec + " 是展示名 gpu_name_set"
                  : (f.gpu_spec || "—") + " ↔ " + (name ?? "?") + (st ? " · 空闲 " + st.idle_gpus + "/" + st.total_gpus : "")}
              </p>
              <div className="grid2">
                <label>
                  <span>价格上限 ¥/小时</span>
                  <input className="mono" type="number" min={0} step={0.05} required value={f.max_price_yuan_per_hr} onChange={(e) => set("max_price_yuan_per_hr", Number(e.target.value))} />
                  <small className="mono quiet">= {Math.round(f.max_price_yuan_per_hr * 1000)} 毫元/小时</small>
                </label>
                <label>
                  <span>镜像 image_uuid</span>
                  {customImage ? (
                    <input className="mono" value={f.image_uuid} placeholder="image-xxxxxxxx" onChange={(e) => set("image_uuid", e.target.value.trim())} />
                  ) : (
                    <select value={f.image_uuid} onChange={(e) => (e.target.value === "__custom" ? setCustomImage(true) : set("image_uuid", e.target.value))}>
                      {IMAGE_PRESETS.map((p) => (
                        <option key={p.uuid} value={p.uuid}>
                          {p.label}
                        </option>
                      ))}
                      <option value="__custom">自定义 image_uuid…</option>
                    </select>
                  )}
                </label>
              </div>
            </>
          ) : (
            <div className="grid2">
              <label>
                <span>GPU（colab new --gpu）</span>
                <select value={f.gpu_spec} onChange={(e) => set("gpu_spec", e.target.value)}>
                  {COLAB_GPUS.map((g) => (
                    <option key={g}>{g}</option>
                  ))}
                </select>
              </label>
              <label className="chk chk-tall">
                <input type="checkbox" checked={f.high_mem} onChange={(e) => set("high_mem", e.target.checked)} />
                --high-mem（高内存池）
              </label>
            </div>
          )}

          <fieldset className="ts-box">
            <legend>
              <label className="chk">
                <input type="checkbox" checked={f.join_tailscale} onChange={(e) => set("join_tailscale", e.target.checked)} />
                加入 tailnet · userspace
              </label>
            </legend>
            <div className="grid3">
              <label>
                <span>标签 tags</span>
                <input className="mono" value={tags} disabled={!f.join_tailscale} onChange={(e) => setTags(e.target.value)} />
              </label>
              <label title="只影响预览；开通请求不含端口字段，后端默认 1055 / 1056">
                <span>SOCKS5 端口</span>
                <input className="mono" type="number" min={1} max={65535} value={ports.socks5} disabled={!f.join_tailscale} onChange={(e) => setPorts((p) => ({ ...p, socks5: Number(e.target.value) }))} />
              </label>
              <label title="只影响预览；开通请求不含端口字段，后端默认 1055 / 1056">
                <span>HTTP 代理端口</span>
                <input className="mono" type="number" min={1} max={65535} value={ports.http} disabled={!f.join_tailscale} onChange={(e) => setPorts((p) => ({ ...p, http: Number(e.target.value) }))} />
              </label>
            </div>
          </fieldset>

          <label>
            <span>开机后命令 bootstrap_cmd（可选）</span>
            <input className="mono" value={f.bootstrap_cmd} placeholder="例如 bash /root/start.sh" onChange={(e) => set("bootstrap_cmd", e.target.value)} />
          </label>

          <div className="drawer-actions">
            {err && <span className="tone-crit mono err">{err}</span>}
            <span className="grow" />
            <button type="button" className="btn" onClick={onClose}>
              取消
            </button>
            <button type="submit" className="btn btn-solid" disabled={busy || !api}>
              {busy ? "开通中…" : f.provider === "autodl" ? "开通（≤ ¥" + f.max_price_yuan_per_hr.toFixed(2) + "/h）" : "申请 Colab 会话"}
            </button>
          </div>
        </div>

        <div className="prov-preview">
          <div className="pv-head">
            <span className="tb-k" title="POST /api/v1/tailscale/bootstrap-preview · 只含占位 AuthKey">BOOTSTRAP PREVIEW</span>
            <div className="seg" role="group" aria-label="脚本类型">
              <button type="button" aria-pressed={tab === "shell"} onClick={() => setTab("shell")}>
                shell
              </button>
              <button type="button" aria-pressed={tab === "python"} onClick={() => setTab("python")}>
                colab python
              </button>
            </div>
            <CopyButton text={f.join_tailscale ? script ?? "" : ""} />
          </div>
          {!f.join_tailscale ? (
            <p className="empty">—</p>
          ) : (
            <pre className="script" aria-live="polite">
              {pvErr ? "预览失败：" + pvErr : script ?? "生成中…"}
            </pre>
          )}
        </div>
      </form>
    </Drawer>
  );
}

function initial(p: ProvisionPrefill | null): ProvisionRequest {
  const provider = p?.provider ?? "autodl";
  const suffix = Math.random().toString(16).slice(2, 5);
  return {
    provider,
    name: provider === "autodl" ? "burst-" + (p?.gpu_spec ?? "gpu").toLowerCase().replace(/[^a-z0-9]+/g, "") + "-" + suffix : "colab-" + suffix,
    role: "actor",
    gpu_spec: provider === "autodl" ? p?.gpu_spec ?? "v-48g" : "T4",
    region: p?.region ?? "westDC2",
    image_uuid: "base-image-l2t43iu6uk",
    max_price_yuan_per_hr: 2.8,
    high_mem: false,
    join_tailscale: true,
    tailscale_tags: ["tag:homelab"],
    bootstrap_cmd: "",
  };
}
