// 面板通用件：指示灯、铭牌、回路页眉、复制按钮、抽屉。
import { useEffect, useRef, useState, type ReactNode } from "react";
import type { FleetNode, NodeStatus } from "../api/types";
import { toast } from "../lib/store";

export type Tone = "ok" | "warn" | "crit" | "off" | "mesh" | "info";

/** 指示灯。beat 变化时外扩一圈（心跳）；breathe 慢呼吸表示进行中。 */
export function Led({ tone, breathe, beat, label }: { tone: Tone; breathe?: boolean; beat?: string | number; label?: string }) {
  return (
    <span className={"led led-" + tone + (breathe ? " breathe" : "")} role={label ? "img" : undefined} aria-label={label} aria-hidden={label ? undefined : true}>
      {beat != null && beat !== "" && <i key={String(beat)} className="beat" />}
    </span>
  );
}

export function statusTone(s: NodeStatus | string): Tone {
  switch (s) {
    case "running":
      return "ok";
    case "starting":
    case "shutting_down":
    case "degraded":
      return "warn";
    case "lost":
      return "crit";
    default:
      return "off";
  }
}

export const STATUS_CN: Record<string, string> = {
  starting: "启动中",
  running: "运行中",
  shutting_down: "关机中",
  shutdown: "已关机",
  degraded: "降级",
  lost: "失联",
};

export function NodeStatusLed({ n }: { n: FleetNode }) {
  const released = n.lifecycle_step === "released";
  const tone = released ? "off" : statusTone(n.status);
  const breathe = !released && (n.status === "starting" || n.status === "shutting_down" || n.lifecycle_step === "releasing");
  return <Led tone={tone} breathe={breathe} label={released ? "已释放" : STATUS_CN[n.status] ?? n.status} />;
}

/** 来源铭牌：靠字形区分 Colab / AutoDL，颜色留给状态。 */
export function Plate({ p }: { p: string }) {
  const t = p === "colab" ? "CB" : p === "autodl" ? "AD" : p === "tailscale" ? "TS" : "FL";
  const title = p === "colab" ? "Google Colab（官方 colab CLI）" : p === "autodl" ? "AutoDL（开发者 OpenAPI）" : p === "tailscale" ? "Tailscale" : "gpufleet 控制面";
  return (
    <abbr className={"plate plate-" + t.toLowerCase()} title={title}>
      {t}
    </abbr>
  );
}

/** 回路铭牌：编号 · 英文代号 · 中文名 · 元信息。 */
export function SectionHead({ no, code, title, meta, children }: { no: string; code: string; title: string; meta?: ReactNode; children?: ReactNode }) {
  return (
    <header className="sec-head">
      <span className="sec-no">{no}</span>
      <h2>
        <span className="sec-code">{code}</span>
        <span className="sec-title">{title}</span>
      </h2>
      {meta && <span className="sec-meta">{meta}</span>}
      {children && <span className="sec-tools">{children}</span>}
    </header>
  );
}

export async function copyText(text: string) {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    // 非安全上下文（非 localhost 的 http）没有剪贴板权限
    return false;
  }
}

export function CopyButton({ text, label = "复制", quiet }: { text: string; label?: string; quiet?: boolean }) {
  const [done, setDone] = useState(false);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);
  return (
    <button
      type="button"
      className={"btn btn-copy" + (quiet ? " btn-quiet" : "")}
      disabled={!text}
      onClick={async () => {
        const ok = await copyText(text);
        if (!ok) toast({ tone: "warn", title: "复制失败，请手动选择文本" });
        setDone(ok);
        clearTimeout(timer.current);
        timer.current = setTimeout(() => setDone(false), 1400);
      }}
      aria-label={label + "：" + text}
    >
      {done ? "已复制" : label}
    </button>
  );
}

/** 一行可复制的命令。 */
export function CmdLine({ label, cmd, note }: { label: string; cmd: string; note?: string }) {
  return (
    <div className="cmd">
      <div className="cmd-label">
        {label}
        {note && <span className="quiet"> · {note}</span>}
      </div>
      <div className="cmd-row">
        <code className="cmd-text">{cmd || "—"}</code>
        <CopyButton text={cmd} />
      </div>
    </div>
  );
}

/** 右侧滑出的抽屉。Esc 关闭，打开时聚焦到抽屉，关闭后焦点回到原处。 */
export function Drawer({ open, onClose, title, sub, wide, children }: { open: boolean; onClose: () => void; title: ReactNode; sub?: ReactNode; wide?: boolean; children: ReactNode }) {
  const ref = useRef<HTMLDivElement>(null);
  const back = useRef<Element | null>(null);
  useEffect(() => {
    if (!open) return;
    back.current = document.activeElement;
    ref.current?.focus();
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !document.querySelector(".renew-layer")) onClose();
    };
    window.addEventListener("keydown", onKey);
    document.body.classList.add("drawer-open");
    return () => {
      window.removeEventListener("keydown", onKey);
      document.body.classList.remove("drawer-open");
      if (back.current instanceof HTMLElement) back.current.focus();
    };
  }, [open, onClose]);
  if (!open) return null;
  return (
    <div className="drawer-layer">
      <div className="drawer-scrim" onClick={onClose} />
      <aside className={"drawer" + (wide ? " drawer-wide" : "")} role="dialog" aria-modal="true" aria-label={typeof title === "string" ? title : undefined} tabIndex={-1} ref={ref}>
        <header className="drawer-head">
          <div className="drawer-title">
            {title}
            {sub && <div className="drawer-sub">{sub}</div>}
          </div>
          <button type="button" className="btn btn-quiet drawer-x" onClick={onClose} aria-label="关闭">
            ESC ✕
          </button>
        </header>
        <div className="drawer-body">{children}</div>
      </aside>
    </div>
  );
}

/** 一格标签 + 值。 */
export function Field({ k, children, wide }: { k: ReactNode; children: ReactNode; wide?: boolean }) {
  return (
    <div className={"kv" + (wide ? " kv-wide" : "")}>
      <dt>{k}</dt>
      <dd>{children}</dd>
    </div>
  );
}

/** 横向进度刻度：value 0..1。 */
export function Gauge({ value, tone = "ink", ticks = 0, label }: { value: number; tone?: "ink" | "warn" | "crit" | "ok"; ticks?: number; label?: string }) {
  const v = Math.max(0, Math.min(1, value));
  return (
    <span className={"gauge gauge-" + tone} role="meter" aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(v * 100)} aria-label={label}>
      <i style={{ width: v * 100 + "%" }} />
      {ticks > 0 && (
        <b className="gauge-ticks" style={{ backgroundSize: 100 / ticks + "% 100%" }} />
      )}
    </span>
  );
}
