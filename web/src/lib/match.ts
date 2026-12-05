// 把节点、库存、探测结果对回到槽位的候选档位上。
import type { Candidate, ColabProbe, FleetNode, StockItem } from "../api/types";

export function candKey(c: Candidate) {
  return c.provider === "colab" ? "colab:" + c.gpu + (c.high_mem ? ":hm" : "") : "autodl:" + c.gpu + "@" + (c.region ?? "");
}

export function candLabel(c: Candidate) {
  if (c.provider === "colab") return c.gpu + (c.high_mem ? " HM" : "");
  return c.gpu + " @ " + (c.region ?? "?");
}

/** 规格号 → 库存展示名（gpu_spec_uuid → gpu_name_set），从库存的 spec_uuid_hint 反查。 */
export function specName(spec: string, stock: StockItem[] | undefined) {
  return stock?.find((s) => s.spec_uuid_hint === spec)?.gpu_model;
}

export function nodeMatches(c: Candidate, n: FleetNode, stock: StockItem[] | undefined) {
  if (c.provider !== n.provider) return false;
  if (c.provider === "colab") {
    const want = c.gpu.toUpperCase();
    const model = n.gpu_model.toUpperCase();
    const hm = /HIGH/i.test(n.machine_shape);
    return (model.includes(" " + want) || model.includes("(" + want + ")") || model.endsWith(want)) && (!c.high_mem || hm);
  }
  if (c.region && n.region !== c.region) return false;
  const name = specName(c.gpu, stock);
  return n.machine_shape.startsWith(c.gpu) || (!!name && n.gpu_model === name);
}

export function probeFor(c: Candidate, probes: ColabProbe[] | undefined) {
  if (c.provider !== "colab") return undefined;
  return probes?.find((p) => p.gpu === c.gpu && !!p.high_mem === !!c.high_mem);
}

export function stockFor(c: Candidate, stock: StockItem[] | undefined) {
  if (c.provider !== "autodl") return undefined;
  return stock?.find((s) => s.spec_uuid_hint === c.gpu && s.region === c.region);
}
