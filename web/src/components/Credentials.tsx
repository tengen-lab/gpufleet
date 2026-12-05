// 凭据与登录抽屉：会话信息、Colab OAuth 两步重连、AutoDL Token 与 Tailscale OAuth 轮换。
// 密钥输入提交后立即清空，从不回显。
import { useEffect, useRef, useState } from "react";
import type { AuthSession, FleetApi, ProvidersAuth } from "../api/types";
import { span, ts } from "../lib/format";
import { toast, useNow } from "../lib/store";
import { Drawer, Field, Led, type Tone } from "./ui";

const keyTone = (s?: string): Tone => (s === "ok" ? "ok" : s === "unconfigured" ? "off" : s === "awaiting_code" || s === "expired" ? "warn" : s ? "crit" : "off");

export function CredentialsDrawer({
  open, focus, api, session, providers, onClose, onLogout, onChanged,
}: {
  open: boolean;
  focus: "" | "colab";
  api: FleetApi | null;
  session: AuthSession | null;
  providers?: ProvidersAuth;
  onClose: () => void;
  onLogout: () => void;
  onChanged: () => void;
}) {
  const now = useNow(1000);
  const colabRef = useRef<HTMLElement>(null);
  const [authUrl, setAuthUrl] = useState("");
  const [oauthCode, setOauthCode] = useState("");
  const [busy, setBusy] = useState("");
  const [balance, setBalance] = useState<number | null>(null);
  const [adToken, setAdToken] = useState("");
  const [ts_, setTs] = useState({ id: "", secret: "", tailnet: "" });

  useEffect(() => {
    if (!open) return;
    setOauthCode("");
    setBalance(null);
    setAuthUrl(providers?.colab.auth_url ?? "");
    if (focus === "colab") setTimeout(() => colabRef.current?.scrollIntoView({ block: "start" }), 50);
  }, [open, focus]); // eslint-disable-line react-hooks/exhaustive-deps

  const go = async (key: string, fn: () => Promise<void>) => {
    if (!api) return;
    setBusy(key);
    try {
      await fn();
      onChanged();
    } catch (e) {
      toast({ tone: "crit", title: "失败", lines: [e instanceof Error ? e.message : String(e)] });
    } finally {
      setBusy("");
    }
  };

  const colab = providers?.colab;
  const left = session?.expires_at ? ts(session.expires_at) - now : NaN;
  const step = colab?.status === "ok" ? 3 : colab?.status === "awaiting_code" || authUrl ? 2 : 1;

  return (
    <Drawer open={open} onClose={onClose} title="凭据与登录" sub={<code>GET /api/v1/providers/auth</code>}>
      <div className="insp">
        <section className="insp-sec">
          <h3>
            <span className="tb-k">SESSION</span> 登录
          </h3>
          {session?.auth_required ? (
            <dl className="kvs">
              <Field k="EMAIL">
                <Led tone={session.authenticated ? "ok" : "warn"} /> <span className="mono">{session.user?.email ?? session.expired_email ?? "—"}</span>
              </Field>
              <Field k="ROLE">
                <span className="mono">{session.user?.role ?? "—"}</span>
              </Field>
              <Field k="EXPIRES">
                <span className={"num" + (left < 10 * 60000 ? " tone-warn" : "")}>{Number.isNaN(left) ? "—" : span(left)}</span>
              </Field>
              <Field k="MAIL">
                <span className="mono">{session.resend_configured ? "resend" : "demo"}</span>
              </Field>
            </dl>
          ) : (
            <p className="mono quiet">auth off</p>
          )}
          {session?.auth_required && (
            <div className="actions">
              <button type="button" className="btn btn-danger-quiet" onClick={onLogout}>
                退出登录
              </button>
            </div>
          )}
        </section>

        <section className="insp-sec" ref={colabRef}>
          <h3>
            <span className="tb-k">COLAB OAUTH</span> <Led tone={keyTone(colab?.status)} breathe={colab?.status === "awaiting_code"} />
            <span className="mono">{colab?.status ?? "—"}</span>
          </h3>
          {colab?.message && <p className="mono tiny tone-warn">{colab.message}</p>}
          <ol className="oauth-steps">
            <li className={step > 1 ? "done" : "cur"}>
              <span className="num">1</span>
              <button
                type="button"
                className={"btn" + (step === 1 ? " btn-solid" : "")}
                disabled={busy !== ""}
                onClick={() =>
                  go("start", async () => {
                    const r = await api!.colabAuthStart(colab?.status === "ok");
                    setAuthUrl(r.auth_url);
                    if (r.auth_url) window.open(r.auth_url, "_blank", "noopener,noreferrer");
                    else if (r.status === "ok") toast({ tone: "ok", title: "Colab 授权有效" });
                  })
                }
              >
                {busy === "start" ? "生成中…" : colab?.status === "ok" ? "强制重新授权" : "生成授权链接"}
              </button>
              {authUrl && (
                <a className="mono tiny oauth-url" href={authUrl} target="_blank" rel="noreferrer noopener">
                  accounts.google.com ↗
                </a>
              )}
            </li>
            <li className={step === 2 ? "cur" : step > 2 ? "done" : ""}>
              <span className="num">2</span>
              <input
                className="mono"
                placeholder="authorization code"
                value={oauthCode}
                disabled={step < 2}
                autoComplete="off"
                spellCheck={false}
                onChange={(e) => setOauthCode(e.target.value.trim())}
              />
              <button
                type="button"
                className="btn btn-solid"
                disabled={step < 2 || !oauthCode || busy !== ""}
                onClick={() =>
                  go("complete", async () => {
                    const r = await api!.colabAuthComplete(oauthCode);
                    setOauthCode("");
                    setAuthUrl("");
                    setBalance(r.balance_cu);
                    toast({ tone: "ok", title: "Colab 已重连", lines: [r.balance_cu.toFixed(2) + " CU"] });
                  })
                }
              >
                {busy === "complete" ? "提交中…" : "提交"}
              </button>
            </li>
            <li className={step === 3 ? "done" : ""}>
              <span className="num">3</span>
              <span className="mono">{balance != null ? balance.toFixed(2) + " CU" : colab?.status === "ok" ? "OK" : "—"}</span>
            </li>
          </ol>
        </section>

        <section className="insp-sec">
          <h3>
            <span className="tb-k">AUTODL TOKEN</span> <Led tone={keyTone(providers?.autodl.status)} /> <span className="mono">{providers?.autodl.status ?? "—"}</span>
            {providers?.autodl.configured && <span className="mono quiet">¥{providers.autodl.available_yuan.toFixed(2)}</span>}
          </h3>
          <form
            className="cred-row"
            onSubmit={(e) => {
              e.preventDefault();
              const v = adToken;
              setAdToken("");
              void go("autodl", async () => {
                await api!.putCredentials({ autodl_token: v });
                toast({ tone: "ok", title: "AutoDL Token 已轮换" });
              });
            }}
          >
            <input className="mono" type="password" autoComplete="off" placeholder="新 Token" value={adToken} onChange={(e) => setAdToken(e.target.value)} />
            <button type="submit" className="btn btn-solid" disabled={!adToken || busy !== ""}>
              {busy === "autodl" ? "更新中…" : "轮换"}
            </button>
          </form>
        </section>

        <section className="insp-sec">
          <h3>
            <span className="tb-k">TAILSCALE OAUTH</span> <Led tone={keyTone(providers?.tailscale.status)} /> <span className="mono">{providers?.tailscale.status ?? "—"}</span>
            {providers?.tailscale.tailnet && <span className="mono quiet">{providers.tailscale.tailnet}</span>}
          </h3>
          <form
            className="cred-grid"
            onSubmit={(e) => {
              e.preventDefault();
              const v = ts_;
              setTs({ id: "", secret: "", tailnet: "" });
              void go("tailscale", async () => {
                await api!.putCredentials({
                  ...(v.id || v.secret ? { tailscale_client_id: v.id, tailscale_client_secret: v.secret } : {}),
                  ...(v.tailnet ? { tailscale_tailnet: v.tailnet } : {}),
                });
                toast({ tone: "ok", title: "Tailscale 凭据已轮换" });
              });
            }}
          >
            <input className="mono" autoComplete="off" placeholder="client_id" value={ts_.id} onChange={(e) => setTs((x) => ({ ...x, id: e.target.value }))} />
            <input className="mono" type="password" autoComplete="off" placeholder="client_secret" value={ts_.secret} onChange={(e) => setTs((x) => ({ ...x, secret: e.target.value }))} />
            <input className="mono" autoComplete="off" placeholder="tailnet" value={ts_.tailnet} onChange={(e) => setTs((x) => ({ ...x, tailnet: e.target.value }))} />
            <button type="submit" className="btn btn-solid" disabled={(!ts_.id && !ts_.secret && !ts_.tailnet) || busy !== ""}>
              {busy === "tailscale" ? "更新中…" : "轮换"}
            </button>
          </form>
        </section>
      </div>
    </Drawer>
  );
}
