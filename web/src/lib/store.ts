// 少量跨组件界面状态：配色、提示条。服务端数据在 useFleet 里。
import { useEffect, useState, useSyncExternalStore } from "react";

export interface Store<T> {
  get(): T;
  set(next: T): void;
  subscribe(fn: () => void): () => void;
}

export function createStore<T>(initial: T, onChange?: (v: T) => void): Store<T> {
  let value = initial;
  const subs = new Set<() => void>();
  return {
    get: () => value,
    set(next) {
      if (Object.is(next, value)) return;
      value = next;
      onChange?.(next);
      subs.forEach((f) => f());
    },
    subscribe(fn) {
      subs.add(fn);
      return () => subs.delete(fn);
    },
  };
}

export const useStore = <T,>(s: Store<T>) => useSyncExternalStore(s.subscribe, s.get);

export type Theme = "auto" | "light" | "dark";
export const theme = createStore<Theme>((document.documentElement.dataset.theme as Theme | undefined) ?? "auto", (t) => {
  if (t === "auto") document.documentElement.removeAttribute("data-theme");
  else document.documentElement.dataset.theme = t;
  try {
    localStorage.setItem("gpufleet-theme", t);
  } catch {
    /* 隐私模式下忽略 */
  }
});

export interface Toast {
  id: number;
  tone: "ok" | "warn" | "crit" | "info";
  title: string;
  lines?: string[];
}
export const toasts = createStore<Toast[]>([]);
let toastSeq = 0;
export function toast(t: Omit<Toast, "id">, ms = 6000) {
  const id = ++toastSeq;
  toasts.set([...toasts.get(), { ...t, id }].slice(-4));
  setTimeout(() => toasts.set(toasts.get().filter((x) => x.id !== id)), ms);
}
export function dismissToast(id: number) {
  toasts.set(toasts.get().filter((x) => x.id !== id));
}

/** 每 interval 毫秒刷新一次的当前时间。 */
export function useNow(interval = 1000) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), interval);
    return () => clearInterval(t);
  }, [interval]);
  return now;
}

export const reducedMotion = () => window.matchMedia?.("(prefers-reduced-motion: reduce)").matches ?? false;
