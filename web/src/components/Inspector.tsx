// 节点检视器：Tailscale、接入命令、保活、动作，以及 AutoDL 安全释放步进器。
import { useEffect, useState } from "react";
import type { FleetApi, FleetNode, NodeAction, TailscaleDevice } from "../api/types";
import { ago, clock, price, span, ts } from "../lib/format";
import { toast, useNow } from "../lib/store";
import { KeepaliveRow } from "./Hunter";
import { CmdLine, CopyButton, Drawer, Field, Led, NodeStatusLed, Plate, STATUS_CN } from "./ui";

const STEPS = [
  { k: "running", label: "running", cn: "运行中" },
  { k: "power_off", label: "power_off", cn: "请求关机" },
  { k: "shutting_down", label: "shutting_down", cn: "关机中" },
  { k: "shutdown", label: "shutdown", cn: "已关机" },
  { k: "releasing", label: "release", cn: "释放中" },
  { k: "released", label: "released", cn: "已释放" },
];

function stepIndex(n: FleetNode) {
  const i = STEPS.findIndex((s) => s.k === n.lifecycle_step);
  if (i >= 0) return i;
  if (n.status === "shutting_down") return 2;
  if (n.status === "shutdown") return 3;
  return 0;
}

interface ActLog {
  at: number;
  action: NodeAction;
  ok: boolean;
  lines: string[];
}

const ACT_CN: Record<NodeAction, string> = {
  ping_keepalive: "立即保活 ping",
  power_on: "开机 power_on",
  power_off: "关机 power_off",
  rejoin_tailscale: "重新加入 tailnet",
  safe_release: "安全释放 safe_release",
};

export function Inspector({ node, devices, api, onClose, onChanged }: { node: FleetNode | null; devices: TailscaleDevice[]; api: FleetApi | null; onClose: () => void; onChanged: () => void }) {
  const now = useNow(1000);
  const [busy, setBusy] = useState<NodeAction | null>(null);
  const [arm, setArm] = useState<NodeAction | null>(null);
  const [log, setLog] = useState<ActLog[]>([]);
  const [reveal, setReveal] = useState(false);
  const id = node?.id;
  useEffect(() => {
    setArm(null);
    setLog([]);
    setReveal(false);
    setBusy(null);
  }, [id]);
  useEffect(() => {
    if (!arm) return;
    const t = setTimeout(() => setArm(null), 5000);
    return () => clearTimeout(t);
  }, [arm]);

  if (!node) return <Drawer open={false} onClose={onClose} title="">{null}</Drawer>;
  const n = node;
  const released = n.lifecycle_step === "released";
  const releasing = n.lifecycle_step === "releasing" || (n.provider === "autodl" && !!n.lifecycle_step && !released && busy === "safe_release");
  const dev = devices.find((d) => d.id === n.tailscale.device_id || d.ip === n.tailscale.ip);
  const isAd = n.provider === "autodl";

  const can: Record<NodeAction, boolean> = {
    ping_keepalive: !isAd && n.keepalive.enabled && (n.status === "running" || n.status === "degraded"),
    power_on: isAd && n.status === "shutdown" && !released,
    power_off: isAd && n.status === "running",
    rejoin_tailscale: n.tailscale.enabled && n.status === "running",
    safe_release: !released && n.lifecycle_step !== "releasing" && n.status !== "lost",
  };
  const danger: NodeAction[] = ["power_off", "safe_release"];

  const run = async (a: NodeAction) => {
    if (!api || busy) return;
    if (danger.includes(a) && arm !== a) {
      setArm(a);
      return;
    }
    setArm(null);
    setBusy(a);
    try {
      const r = await api.action(n.id, a);
      setLog((l) => [{ at: Date.now(), action: a, ok: r.ok, lines: r.steps }, ...l].slice(0, 6));
      toast({ tone: "ok", title: ACT_CN[a] + " · " + n.name, lines: r.steps });
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      setLog((l) => [{ at: Date.now(), action: a, ok: false, lines: [msg] }, ...l].slice(0, 6));
      toast({ tone: "crit", title: ACT_CN[a] + " 失败", lines: [msg] });
    } finally {
      setBusy(null);
      onChanged();
    }
  };

  const cur = stepIndex(n);
  const tsIp = n.tailscale.ip;
  const sessionFlag = "-s " + n.name;

  return (
    <Drawer
      open
      onClose={onClose}
      title={
        <span className="insp-title">
          <NodeStatusLed n={n} />
          <b className="mono">{n.name}</b>
          <Plate p={n.provider} />
          <span className="st">{released ? "已释放" : STATUS_CN[n.status] ?? n.status}</span>
        </span>
      }
      sub={
        <span className="mono">
          {n.id} · {n.gpu_model}
          {n.gpu_count > 1 ? " ×" + n.gpu_count : ""} · {n.vram_gb * n.gpu_count} GB · {price(n.cost_per_hour, n.currency)} · 运行 {span(now - ts(n.created_at))}
        </span>
      }
    >
      <div className="insp">
        <section className="insp-sec">
          <h3>
            <span className="tb-k">TAILSCALE</span> 组网
          </h3>
          {n.tailscale.enabled ? (
            <dl className="kvs">
              <Field k="100.x IP">
                <span className={"mono big-ip " + (n.tailscale.online ? "tone-mesh" : "quiet")}>{tsIp || "等待加入…"}</span> {tsIp && <CopyButton text={tsIp} quiet />}
              </Field>
              <Field k="在线">
                <Led tone={n.tailscale.online ? "mesh" : "off"} /> {n.tailscale.online ? "在线" : "离线"} <span className="quiet mono">· {ago(n.tailscale.last_seen_at, now)}</span>
              </Field>
              <Field k="主机名">
                <span className="mono">{n.tailscale.hostname}</span>
              </Field>
              <Field k="网络模式">
                <span className="mono">{n.tailscale.mode || "userspace"}</span>
              </Field>
              <Field k="中继 / DERP">
                <span className="mono">{n.tailscale.relay || "—"}</span>
              </Field>
              <Field k="设备">
                {dev ? (
                  <span className="mono">
                    {dev.tags.join(" ")} · {dev.ephemeral ? "ephemeral" : "persistent"} · v{dev.client_version}
                  </span>
                ) : (
                  <span className="quiet">—</span>
                )}
              </Field>
            </dl>
          ) : (
            <p className="quiet">未启用</p>
          )}
        </section>

        <section className="insp-sec">
          <h3>
            <span className="tb-k">ACCESS</span> 接入
          </h3>
          {isAd ? (
            <>
              <CmdLine label="AutoDL SSH" cmd={n.ssh_command} />
              {n.root_password ? (
                <div className="cmd">
                  <div className="cmd-label">root 密码</div>
                  <div className="cmd-row">
                    <code className="cmd-text">{reveal ? n.root_password : "•".repeat(14)}</code>
                    <button
                      type="button"
                      className="btn"
                      onPointerDown={() => setReveal(true)}
                      onPointerUp={() => setReveal(false)}
                      onPointerLeave={() => setReveal(false)}
                      onKeyDown={(e) => (e.key === " " || e.key === "Enter") && setReveal(true)}
                      onKeyUp={() => setReveal(false)}
                      onBlur={() => setReveal(false)}
                    >
                      按住显示
                    </button>
                    <CopyButton text={n.root_password} />
                  </div>
                </div>
              ) : (
                <Field k="root 密码">
                  <span className="quiet" title="契约未定义 root_password 字段">—</span>
                </Field>
              )}
              {n.jupyter_url && (
                <p className="mono tiny">
                  Jupyter：
                  <a href={n.jupyter_url} target="_blank" rel="noreferrer noopener">
                    {n.jupyter_url}
                  </a>
                </p>
              )}
            </>
          ) : (
            <>
              <CmdLine label="colab exec" cmd={"echo 'import torch; print(torch.cuda.get_device_name())' | colab exec " + sessionFlag} />
              <CmdLine label="colab ls" cmd={"colab ls " + sessionFlag + " /content"} />
            </>
          )}
          {n.tailscale.enabled && tsIp && (
            <>
              <CmdLine label="ssh · tailnet" cmd={"ssh root@" + tsIp} />
              <CmdLine label="容器内 SOCKS5" cmd="export ALL_PROXY=socks5h://localhost:1055" />
            </>
          )}
        </section>

        {!isAd && n.keepalive.enabled && (
          <section className="insp-sec">
            <h3>
              <span className="tb-k">KEEPALIVE</span> 保活
            </h3>
            <ul className="ka-list">
              <KeepaliveRow n={n} now={now} />
            </ul>
            <p className="mono tiny quiet">fail ×{n.keepalive.consecutive_failures} · lost ×{n.keepalive.lost_streak}</p>
          </section>
        )}

        <section className="insp-sec">
          <h3>
            <span className="tb-k">ACTIONS</span> 动作
          </h3>
          <div className="actions">
            {(["ping_keepalive", "rejoin_tailscale", "power_on", "power_off"] as NodeAction[]).map((a) => (
              <button
                key={a}
                type="button"
                className={"btn" + (danger.includes(a) ? (arm === a ? " btn-danger" : " btn-danger-quiet") : "")}
                disabled={!can[a] || !!busy}
                onClick={() => run(a)}
                title={"POST /api/v1/nodes/" + encodeURIComponent(n.id) + "/action {action: " + a + "}"}
              >
                {busy === a ? "执行中…" : arm === a ? "再点一次确认" : ACT_CN[a]}
              </button>
            ))}
          </div>
          {log.length > 0 && (
            <ol className="act-log mono">
              {log.map((l, i) => (
                <li key={i} className={l.ok ? "" : "tone-crit"}>
                  <time>{clock(new Date(l.at).toISOString())}</time> {l.action}: {l.lines.join(" → ") || "ok"}
                </li>
              ))}
            </ol>
          )}
        </section>

        <section className="insp-sec">
          <h3>
            <span className="tb-k">SAFE RELEASE</span> {isAd ? "AutoDL 安全释放状态机" : "释放 Colab 会话"}
          </h3>
          {isAd ? (
            <>
              <ol className="stepper" aria-label="安全释放进度">
                {STEPS.map((s, i) => {
                  const state = released || i < cur ? "done" : i === cur ? "cur" : "todo";
                  return (
                    <li key={s.k} className={"step step-" + state + (i === cur && (releasing || n.status === "shutting_down") ? " is-moving" : "")} aria-current={i === cur ? "step" : undefined}>
                      <i className="step-dot" />
                      <span className="mono">{s.label}</span>
                      <small>{s.cn}</small>
                    </li>
                  );
                })}
              </ol>
              <div
                className={"bypass" + (cur >= 3 ? " is-open" : "")}
                title="AutoDL 只接受 status == shutdown 的实例调用 release；running / shutting_down 直接释放会被拒绝。safe_release 由控制面执行 power_off → 轮询 status → release，并删除 tailnet 设备。"
              >
                <span className="mono">{n.status}</span>
                <span className="bypass-wire" aria-hidden="true">
                  <span className="lock">
                    <svg viewBox="0 0 14 16">
                      <rect x="1.5" y="7" width="11" height="8" />
                      <path d={cur >= 3 ? "M4 7V4.5a3 3 0 0 1 6 0" : "M4 7V4.5a3 3 0 0 1 6 0V7"} />
                    </svg>
                  </span>
                </span>
                <span className="mono">release</span>
                <span className="mono bypass-gate">{cur >= 3 ? "status == shutdown ✓" : "需 status == shutdown"}</span>
              </div>
            </>
          ) : (
            <p className="mono tiny quiet" title="由调度器执行 colab stop；保活器结构上无法释放">scheduler → colab stop {sessionFlag}</p>
          )}
          <div className="actions">
            <button type="button" className={"btn " + (arm === "safe_release" ? "btn-danger" : "btn-danger-quiet")} disabled={!can.safe_release || !!busy} onClick={() => run("safe_release")}>
              {busy === "safe_release" ? "释放中…" : arm === "safe_release" ? "确认释放 " + n.name + "？再点一次" : released ? "已释放" : "安全释放 safe_release"}
            </button>
          </div>
        </section>
      </div>
    </Drawer>
  );
}
