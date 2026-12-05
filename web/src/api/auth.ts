// 认证信号：任何受保护接口返回 401 时，把“需要登录 / 会话过期”广播给界面。
// 界面据此叠加续期弹窗，不卸载工作区，不清空草稿。
import { createStore } from "../lib/store";

export interface AuthSignal {
  /** 0 = 正常；每次收到 401 递增，界面据此弹出 */
  seq: number;
  expired: boolean;
  email: string;
}

export const authSignal = createStore<AuthSignal>({ seq: 0, expired: false, email: "" });

export class AuthError extends Error {
  constructor(public expired: boolean, public email: string, message = "authentication required") {
    super("401 " + message);
    this.name = "AuthError";
  }
}

/** 记录一次 401，并返回可抛出的错误。 */
export function failAuth(body: { session_expired?: boolean; code?: string; expired_email?: string; error?: string } | undefined) {
  const expired = !!body?.session_expired || body?.code === "session_expired";
  const email = body?.expired_email ?? "";
  const cur = authSignal.get();
  if (!cur.seq || cur.expired !== expired || (email && cur.email !== email)) authSignal.set({ seq: cur.seq + 1, expired, email: email || cur.email });
  return new AuthError(expired, email, body?.error);
}

export function clearAuthSignal() {
  authSignal.set({ seq: 0, expired: false, email: "" });
}

export const isAuthError = (e: unknown): e is AuthError => e instanceof AuthError;
