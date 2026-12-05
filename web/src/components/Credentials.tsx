// 凭据与登录抽屉：会话信息、Agent API Keys、Colab OAuth 两步重连、AutoDL Token 与 Tailscale OAuth 轮换。
// 密钥输入提交后立即清空，从不回显；新签发的 Agent Key 明文只显示一次。
import { useCallback, useEffect, useRef, useState } from "react";
import { ApiError } from "../api/live";
import type { ApiKeyItem, AuthSession, CreateApiKeyResponse, FleetApi, ProvidersAuth } from "../api/types";
import { ago, span, ts } from "../lib/format";
import { toast, useNow } from "../lib/store";
import { CmdLine, CopyButton, Drawer, Field, Led, type Tone } from "./ui";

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

        <AgentKeys api={api} session={session} />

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

// ---------------------------------------------------------------- AGENT API KEYS
// 抽屉关闭时 Drawer 返回 null，本组件随之卸载：明文 Token 只活在这里的 state 中，关抽屉即清空，从不写入 localStorage。

type KeysState = { kind: "loading" } | { kind: "ok"; keys: ApiKeyItem[] } | { kind: "off"; code: string; short: string; why: string };

const TTL_OPTS: { days: number; label: string; title: string }[] = [
  { days: 0, label: "永久", title: "ttl_days=0：永不过期" },
  { days: 30, label: "30 天", title: "ttl_days=30" },
  { days: 90, label: "90 天", title: "ttl_days=90" },
];

const SCOPE_TITLE: Record<string, string> = {
  full: "full：读写控制，可开通 / 释放节点、管理 API Key",
  read: "read：只读观测，GET 接口与 SSE 事件流；变更接口返回 403",
};

/** 把列表接口的失败归类为“不可用”，只影响本区块。 */
function keysUnavailable(e: unknown): { code: string; short: string; why: string } {
  const msg = e instanceof Error ? e.message : String(e);
  const status = e instanceof ApiError ? e.status : Number(/^(\d{3})\b/.exec(msg)?.[1] ?? 0);
  if (status === 404) return { code: "404", short: "不支持", why: "后端版本较旧，没有 /api/v1/auth/keys" };
  if (status === 403) return { code: "403", short: "需要 full", why: "当前凭据为 read 作用域，管理 Key 需要 full" };
  if (status === 401) return { code: "401", short: "需登录", why: "登录后才能管理 Key" };
  return { code: status ? String(status) : "ERR", short: "不可用", why: msg };
}

function ScopeTag({ scope }: { scope: string }) {
  return (
    <abbr className={"tag key-scope key-scope-" + (scope === "full" ? "full" : "read")} title={SCOPE_TITLE[scope] ?? scope}>
      {scope.toUpperCase()}
    </abbr>
  );
}

function SourceTag({ source }: { source: string }) {
  return source === "env" ? (
    <abbr className="tag key-src key-src-env" title="环境变量静态 Key（GPUFLEET_API_KEY / GPUFLEET_API_KEYS），只能改环境变量后重启，不能在 Web 吊销">
      ENV
    </abbr>
  ) : (
    <abbr className="tag key-src" title="持久化托管 Key，服务端只存 SHA-256 哈希">
      {source.toUpperCase()}
    </abbr>
  );
}

function expiry(k: ApiKeyItem, now: number) {
  if (!k.expires_at) return { text: "∞", tone: "" };
  const left = ts(k.expires_at) - now;
  if (Number.isNaN(left)) return { text: "—", tone: "" };
  if (left <= 0) return { text: "已过期", tone: "tone-crit" };
  return { text: span(left), tone: left < 3 * 24 * 3600000 ? "tone-warn" : "" };
}

function AgentKeys({ api, session }: { api: FleetApi | null; session: AuthSession | null }) {
  const now = useNow(5000);
  const [state, setState] = useState<KeysState>({ kind: "loading" });
  const [name, setName] = useState("");
  const [scope, setScope] = useState<"full" | "read">("full");
  const [ttl, setTtl] = useState(0);
  const [busy, setBusy] = useState("");
  const [minted, setMinted] = useState<CreateApiKeyResponse | null>(null);
  const [arm, setArm] = useState("");
  const armTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => clearTimeout(armTimer.current), []);

  const load = useCallback(async () => {
    if (!api) return;
    try {
      const keys = await api.apiKeys();
      setState({ kind: "ok", keys: keys ?? [] });
    } catch (e) {
      setState({ kind: "off", ...keysUnavailable(e) });
    }
  }, [api]);

  // 原位续期后（authenticated 变化）重新拉取，避免停在 401
  const authed = session?.authenticated;
  useEffect(() => {
    setState({ kind: "loading" });
    void load();
  }, [load, authed]);

  const origin = location.origin;
  const readOnly = session?.scope === "read";
  const canManage = state.kind === "ok" && !readOnly;
  const keys = state.kind === "ok" ? state.keys : [];
  const trimmed = name.trim();

  const mint = async () => {
    if (!api || !trimmed) return;
    setBusy("mint");
    try {
      const r = await api.createApiKey({ name: trimmed, scope, ttl_days: ttl });
      setMinted(r);
      setName("");
      toast({ tone: "ok", title: "已签发 " + r.key.name, lines: [r.key.prefix + " · " + r.key.scope] });
      await load();
    } catch (e) {
      toast({ tone: "crit", title: "签发失败", lines: [e instanceof Error ? e.message : String(e)] });
    } finally {
      setBusy("");
    }
  };

  const revoke = async (k: ApiKeyItem) => {
    if (!api) return;
    if (arm !== k.id) {
      setArm(k.id);
      clearTimeout(armTimer.current);
      armTimer.current = setTimeout(() => setArm(""), 4000);
      return;
    }
    clearTimeout(armTimer.current);
    setArm("");
    setBusy("revoke:" + k.id);
    try {
      await api.revokeApiKey(k.id);
      if (minted?.key.id === k.id) setMinted(null);
      toast({ tone: "ok", title: "已吊销 " + k.name, lines: [k.prefix] });
      await load();
    } catch (e) {
      toast({ tone: "crit", title: "吊销失败", lines: [e instanceof Error ? e.message : String(e)] });
    } finally {
      setBusy("");
    }
  };

  const tok = minted?.token ?? "";

  return (
    <section className="insp-sec agent-keys">
      <h3>
        <span className="tb-k">AGENT API KEYS</span>
        <Led tone={state.kind === "ok" ? (keys.length ? "ok" : "off") : state.kind === "loading" ? "off" : "warn"} breathe={state.kind === "loading"} />
        <span className="mono">{state.kind === "ok" ? keys.length : state.kind === "loading" ? "…" : state.code}</span>
        {session?.auth_method && session.auth_method !== "session" && (
          <span className="mono quiet tiny" title={"当前请求鉴权方式 auth_method=" + session.auth_method + (session.scope ? " · scope=" + session.scope : "")}>
            {session.auth_method}
            {session.scope ? " · " + session.scope : ""}
          </span>
        )}
      </h3>

      {state.kind === "off" && (
        <p className="key-off mono tiny" title={state.why}>
          <span className="tone-warn">/auth/keys</span> <span className="quiet">{state.short}</span>
          {state.code !== "404" && (
            <button type="button" className="btn btn-quiet btn-copy" onClick={() => { setState({ kind: "loading" }); void load(); }}>
              重试
            </button>
          )}
        </p>
      )}

      {canManage && (
        <form
          className="key-form"
          onSubmit={(e) => {
            e.preventDefault();
            void mint();
          }}
        >
          <input
            className="mono key-name"
            placeholder="claude-code / openclaw"
            aria-label="Key 名称"
            maxLength={80}
            autoComplete="off"
            spellCheck={false}
            value={name}
            onChange={(e) => setName(e.target.value)}
          />
          <div className="seg" role="group" aria-label="作用域">
            {(["full", "read"] as const).map((s) => (
              <button key={s} type="button" aria-pressed={scope === s} title={SCOPE_TITLE[s]} onClick={() => setScope(s)}>
                {s.toUpperCase()} <span className="quiet">{s === "full" ? "读写" : "只读"}</span>
              </button>
            ))}
          </div>
          <div className="seg" role="group" aria-label="有效期">
            {TTL_OPTS.map((o) => (
              <button key={o.days} type="button" aria-pressed={ttl === o.days} title={o.title} onClick={() => setTtl(o.days)}>
                {o.label}
              </button>
            ))}
          </div>
          <button type="submit" className="btn btn-solid" disabled={!trimmed || busy !== ""}>
            {busy === "mint" ? "签发中…" : "签发 Key"}
          </button>
        </form>
      )}

      {tok && minted && (
        <div className="key-reveal" role="status">
          <div className="key-reveal-head">
            <span className="tb-k tone-warn" title="明文只在签发时返回这一次；关闭抽屉即清空，服务端只存哈希">ONE-TIME · 仅显示一次</span>
            <b className="mono">{minted.key.name}</b>
            <ScopeTag scope={minted.key.scope} />
            <span className="num quiet tiny">{minted.key.expires_at ? "EXP " + minted.key.expires_at.slice(0, 10) : "EXP ∞"}</span>
            <span className="grow" />
            <button type="button" className="btn btn-quiet btn-copy" onClick={() => setMinted(null)} title="清空明文">
              已保存 ✕
            </button>
          </div>
          <CmdLine label="TOKEN" cmd={tok} />
          <CmdLine label="curl" cmd={"curl -sS -H 'Authorization: Bearer " + tok + "' " + origin + "/api/v1/overview"} />
          <CmdLine label="CLI" cmd={"GPUFLEET_URL=" + origin + " GPUFLEET_API_KEY=" + tok + " gpufleet api overview"} />
        </div>
      )}

      {state.kind === "ok" &&
        (keys.length ? (
          <ul className="key-roster">
            {keys.map((k) => {
              const ex = expiry(k, now);
              const armed = arm === k.id;
              return (
                <li key={k.id} className={ex.tone === "tone-crit" ? "is-expired" : ""}>
                  <span className="key-line">
                    <b className="mono key-n" title={k.id}>{k.name}</b>
                    <ScopeTag scope={k.scope} />
                    <SourceTag source={k.source} />
                    <span className="grow" />
                    {k.source === "managed" ? (
                      <button
                        type="button"
                        className={"btn btn-copy " + (armed ? "btn-danger" : "btn-danger-quiet")}
                        disabled={readOnly || (busy !== "" && busy !== "revoke:" + k.id)}
                        onClick={() => void revoke(k)}
                        title={armed ? "再点一次确认吊销" : "吊销后使用该 Key 的 Agent 立即收到 401"}
                      >
                        {busy === "revoke:" + k.id ? "吊销中…" : armed ? "确认吊销" : "吊销"}
                      </button>
                    ) : (
                      <span className="key-lock mono tiny quiet" title="env Key 不可通过 Web 吊销">
                        只读
                      </span>
                    )}
                  </span>
                  <span className="key-meta num tiny">
                    <code className="key-prefix">{k.prefix || "—"}</code>
                    <span title={k.expires_at || "永不过期"}>
                      <i className="quiet">EXP</i> <span className={ex.tone}>{ex.text}</span>
                    </span>
                    <span title={k.last_used_at || "从未使用"}>
                      <i className="quiet">USED</i> {k.last_used_at ? ago(k.last_used_at, now) : "—"}
                    </span>
                    {k.created_by && (
                      <span className="quiet key-by" title={k.created_at}>
                        {k.created_by}
                      </span>
                    )}
                  </span>
                </li>
              );
            })}
          </ul>
        ) : (
          <p className="mono tiny quiet">无 Key</p>
        ))}

      <div className="key-disco">
        <span className="tb-k" title="公开接口，无需鉴权；把链接交给 Agent 即可自发现全部接口">DISCOVERY</span>
        <span className="key-disco-row">
          <a className="mono tiny" href="/api/v1/agent-guide?format=markdown" target="_blank" rel="noreferrer noopener" title="Agent 快速上手手册（Markdown）">
            agent-guide.md ↗
          </a>
          <CopyButton quiet text={origin + "/api/v1/agent-guide?format=markdown"} label="复制" />
        </span>
        <span className="key-disco-row">
          <a className="mono tiny" href="/api/v1/openapi.json" target="_blank" rel="noreferrer noopener" title="OpenAPI 3.1.0 规范">
            openapi.json ↗
          </a>
          <CopyButton quiet text={origin + "/api/v1/openapi.json"} label="复制" />
        </span>
      </div>
    </section>
  );
}
