// 读数格式：数字一律等宽，金额区分 ¥ 与 CU，时间用本地时钟。

const grp = new Intl.NumberFormat("en-US");

export const yuan = (x: number | undefined, d = 2) => (x == null || Number.isNaN(x) ? "—" : "¥" + x.toFixed(d));
export const cu = (x: number | undefined, d = 2) => (x == null || Number.isNaN(x) ? "—" : x.toFixed(d) + " CU");
export const milli = (x: number | undefined) => (x == null ? "—" : grp.format(Math.round(x)));
export const int = (x: number | undefined) => (x == null ? "—" : grp.format(x));

export function price(x: number, currency: string) {
  return currency === "CU" ? x.toFixed(2) + " CU/h" : "¥" + x.toFixed(2) + "/h";
}

export function ts(isoStr: string | undefined) {
  if (!isoStr) return NaN;
  return Date.parse(isoStr);
}

/** 本地时钟 HH:MM:SS */
export function clock(isoStr: string | undefined) {
  const t = ts(isoStr);
  if (Number.isNaN(t)) return "--:--:--";
  const d = new Date(t);
  return [d.getHours(), d.getMinutes(), d.getSeconds()].map((n) => String(n).padStart(2, "0")).join(":");
}

/** 7s / 2m41s / 3h05m / 2d4h */
export function span(ms: number) {
  if (!Number.isFinite(ms)) return "—";
  const s = Math.max(0, Math.floor(ms / 1000));
  if (s < 60) return s + "s";
  const m = Math.floor(s / 60);
  if (m < 60) return m + "m" + String(s % 60).padStart(2, "0") + "s";
  const h = Math.floor(m / 60);
  if (h < 48) return h + "h" + String(m % 60).padStart(2, "0") + "m";
  return Math.floor(h / 24) + "d" + (h % 24) + "h";
}

export function ago(isoStr: string | undefined, now: number) {
  const t = ts(isoStr);
  if (Number.isNaN(t)) return "—";
  const d = now - t;
  if (d < 3000) return "刚刚";
  return span(d) + "前";
}

export function mmss(ms: number) {
  const s = Math.max(0, Math.ceil(ms / 1000));
  return String(Math.floor(s / 60)).padStart(2, "0") + ":" + String(s % 60).padStart(2, "0");
}

export function runway(balance: number, rate: number) {
  if (!(rate > 0)) return "∞";
  const h = balance / rate;
  if (h > 24 * 14) return Math.round(h / 24) + " 天";
  return h.toFixed(h < 10 ? 1 : 0) + " h";
}

/** AutoDL 区域代码 → 中文名（仅 docs/autodl-api.md 明确给出的几个）。 */
export const REGION_CN: Record<string, string> = {
  westDC2: "西北企业区",
  westDC3: "西北B区",
  beijingDC1: "北京A区",
  beijingDC2: "北京B区",
};

export const KNOWN_REGIONS = [
  "westDC2", "westDC3", "beijingDC1", "beijingDC2", "beijingDC3", "beijingDC4",
  "neimengDC1", "neimengDC3", "foshanDC1", "chongqingDC1", "yangzhouDC1",
];

export const COLAB_GPUS = ["T4", "L4", "G4", "A100", "H100"];
