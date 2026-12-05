// 单个面板出错时只让这一块变成故障灯，不让整页卸载（未保存的抽屉草稿也就不会丢）。
import { Component, type ReactNode } from "react";

export class PanelGuard extends Component<{ name: string; children: ReactNode }, { err: string }> {
  state = { err: "" };
  static getDerivedStateFromError(e: unknown) {
    return { err: e instanceof Error ? e.message : String(e) };
  }
  render() {
    if (!this.state.err) return this.props.children;
    return (
      <section className="panel panel-fault" role="alert">
        <span className="led led-crit" aria-hidden="true" /> <b className="mono">{this.props.name}</b> <code>{this.state.err}</code>{" "}
        <button type="button" className="btn btn-quiet" onClick={() => this.setState({ err: "" })}>
          重试
        </button>
      </section>
    );
  }
}
