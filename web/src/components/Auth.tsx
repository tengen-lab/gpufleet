// 邮箱验证码登录（Resend OTP + 邮件内一键链接）与会话过期原位续期。
import { useEffect, useRef, useState } from "react";
import type { AuthSession, FleetApi } from "../api/types";
import { mmss } from "../lib/format";
import { useNow } from "../lib/store";
import { Led } from "./ui";

export function AuthPanel({ api, mode, email0, onDone, onCancel }: { api: FleetApi; mode: "login" | "renew"; email0?: string; onDone: (s: AuthSession) => void; onCancel?: () => void }) {
  const now = useNow(500);
  const [email, setEmail] = useState(email0 ?? "");
  const [code, setCode] = useState("");
  const [sent, setSent] = useState<{ at: number; cooldown: number; ttl: number; demo?: string } | null>(null);
  const [busy, setBusy] = useState<"" | "send" | "verify">("");
  const [err, setErr] = useState("");
  const codeRef = useRef<HTMLInputElement>(null);
  const emailRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    (email0 ? codeRef : emailRef).current?.focus();
  }, [email0]);

  const t = Math.max(now, Date.now());
  const cool = sent ? Math.max(0, sent.at + sent.cooldown * 1000 - t) : 0;
  const ttl = sent ? Math.max(0, sent.at + sent.ttl * 1000 - t) : 0;

  const send = async () => {
    setBusy("send");
    setErr("");
    try {
      const r = await api.sendCode(email.trim());
      setSent({ at: Date.now(), cooldown: r.cooldown_sec || 60, ttl: r.expires_in_sec || 600, demo: r.demo_code });
      setCode("");
      setTimeout(() => codeRef.current?.focus(), 0);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy("");
    }
  };

  const verify = async (c = code) => {
    if (c.length !== 6 || busy) return;
    setBusy("verify");
    setErr("");
    try {
      await api.verifyCode(email.trim(), c);
      onDone(await api.authSession());
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
      setCode("");
      codeRef.current?.focus();
    } finally {
      setBusy("");
    }
  };

  return (
    <form
      className={"auth auth-" + mode}
      onSubmit={(e) => {
        e.preventDefault();
        if (sent) void verify();
        else void send();
      }}
    >
      <div className="auth-head">
        <Led tone={mode === "renew" ? "warn" : "off"} breathe={mode === "renew"} />
        <span className="tb-k">{mode === "renew" ? "SESSION EXPIRED" : "SIGN IN"}</span>
        <b>{mode === "renew" ? (onCancel ? "原位续期" : "会话过期 · 原位续期") : "登录 gpufleet"}</b>
        {onCancel && (
          <button type="button" className="btn btn-quiet" onClick={onCancel} aria-label="取消续期">
            ✕
          </button>
        )}
      </div>

      <label>
        <span className="tb-k">EMAIL</span>
        <div className="auth-row">
          <input ref={emailRef} className="mono" type="email" autoComplete="email" required value={email} onChange={(e) => setEmail(e.target.value)} placeholder="you@example.com" />
          <button type="button" className={"btn" + (sent ? "" : " btn-solid")} disabled={!email || busy !== "" || cool > 0} onClick={() => void send()}>
            {busy === "send" ? "发送中…" : cool > 0 ? "重发 " + Math.ceil(cool / 1000) + "s" : sent ? "重发" : "发送验证码"}
          </button>
        </div>
      </label>

      <label className={sent ? "" : "is-idle"}>
        <span className="tb-k">
          CODE {sent && <span className={"num" + (ttl < 60000 ? " tone-warn" : "")}>· {mmss(ttl)}</span>}
        </span>
        <div className="auth-row">
          <input
            ref={codeRef}
            className="code-input num"
            inputMode="numeric"
            autoComplete="one-time-code"
            maxLength={6}
            disabled={!sent}
            value={code}
            aria-label="6 位验证码"
            onChange={(e) => {
              const v = e.target.value.replace(/\D/g, "").slice(0, 6);
              setCode(v);
              if (v.length === 6) void verify(v);
            }}
          />
          <button type="submit" className="btn btn-solid" disabled={!sent || code.length !== 6 || busy !== ""}>
            {busy === "verify" ? "校验中…" : mode === "renew" ? "续期" : "登录"}
          </button>
        </div>
      </label>

      {sent?.demo && (
        <button
          type="button"
          className="demo-code"
          onClick={() => {
            setCode(sent.demo!);
            void verify(sent.demo!);
          }}
        >
          <span className="tb-k">DEMO CODE</span>
          <b className="num">{sent.demo}</b>
          <span>填入</span>
        </button>
      )}
      {sent && !sent.demo && <p className="auth-hint mono">✉ {email} · magic link</p>}
      {err && <p className="tone-crit mono err">{err}</p>}
    </form>
  );
}

export function LoginScreen({ api, onDone, onSim }: { api: FleetApi; onDone: (s: AuthSession) => void; onSim: () => void }) {
  return (
    <div className="login-screen">
      <div className="login-plate">
        <div className="login-brand">
          <svg className="mark" viewBox="0 0 22 30" aria-hidden="true">
            {[0, 1, 2].map((r) => [0, 1].map((c) => <rect key={r + "-" + c} x={2 + c * 10} y={2 + r * 10} width="8" height="6" className={c === 0 && r === 0 ? "mark-on" : "mark-off"} />))}
          </svg>
          <b>gpufleet</b>
          {api.kind !== "sim" && (
            <button type="button" className="btn btn-quiet mono" onClick={onSim}>
              SIM →
            </button>
          )}
        </div>
        <AuthPanel api={api} mode="login" onDone={onDone} />
      </div>
    </div>
  );
}

export function RenewModal({ api, email, onDone, onCancel }: { api: FleetApi; email: string; onDone: (s: AuthSession) => void; onCancel?: () => void }) {
  return (
    <div className="renew-layer" role="dialog" aria-modal="true" aria-label="会话过期，续期">
      <div className="renew-scrim" />
      <div className="renew-plate">
        <AuthPanel api={api} mode="renew" email0={email} onDone={onDone} onCancel={onCancel} />
      </div>
    </div>
  );
}
