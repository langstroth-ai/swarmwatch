import type { Edge, Run, Tree } from "./api";

export interface TreeNode {
  run: Run;
  edge?: Edge; // the edge from the parent to this run
  children: TreeNode[];
  depth: number;
}

/**
 * buildTree turns the flat API tree into nested nodes. Children are ordered
 * by start time. Runs not reachable from the root (should not happen, but
 * data can be partial) are attached to the root so they stay visible.
 */
export function buildTree(t: Tree): TreeNode | null {
  const byId = new Map(t.runs.map((r) => [r.id, r]));
  const root = byId.get(t.root_id);
  if (!root) return null;
  const kids = new Map<string, Edge[]>();
  for (const e of t.edges) {
    if (!byId.has(e.from) || !byId.has(e.to)) continue;
    const list = kids.get(e.from) ?? [];
    list.push(e);
    kids.set(e.from, list);
  }
  const seen = new Set<string>();
  const make = (run: Run, depth: number, edge?: Edge): TreeNode => {
    seen.add(run.id);
    const children = (kids.get(run.id) ?? [])
      .filter((e) => !seen.has(e.to))
      .map((e) => ({ e, r: byId.get(e.to)! }))
      .sort((a, b) => a.r.start.localeCompare(b.r.start))
      .map(({ e, r }) => make(r, depth + 1, e));
    return { run, edge, children, depth };
  };
  const node = make(root, 0);
  for (const r of t.runs) {
    if (!seen.has(r.id)) node.children.push(make(r, 1));
  }
  return node;
}

/** stats returns depth and max fan-out of a tree. */
export function stats(n: TreeNode): { depth: number; fanout: number; runs: number } {
  let depth = n.depth;
  let fanout = n.children.length;
  let runs = 1;
  for (const c of n.children) {
    const s = stats(c);
    depth = Math.max(depth, s.depth);
    fanout = Math.max(fanout, s.fanout);
    runs += s.runs;
  }
  return { depth, fanout, runs };
}

/** flatten lists a tree's nodes depth-first, in display order. */
export function flatten(n: TreeNode, out: TreeNode[] = []): TreeNode[] {
  out.push(n);
  for (const c of n.children) flatten(c, out);
  return out;
}

/** timeRange is the [min start, max end] of runs in epoch ms. */
export function timeRange(runs: { start: string; end: string }[]): [number, number] {
  let lo = Infinity;
  let hi = -Infinity;
  for (const r of runs) {
    const s = Date.parse(r.start);
    const e = Date.parse(r.end);
    if (Number.isFinite(s)) lo = Math.min(lo, s);
    if (Number.isFinite(e)) hi = Math.max(hi, e);
    if (Number.isFinite(s)) hi = Math.max(hi, s);
  }
  if (!Number.isFinite(lo)) return [0, 1];
  return [lo, Math.max(hi, lo + 1)];
}

/**
 * prune keeps the nodes that match keep and every ancestor on the way to
 * one, so a filtered tree still shows where each match sits. The root is
 * always kept.
 */
export function prune(n: TreeNode, keep: (n: TreeNode) => boolean): TreeNode {
  const walk = (x: TreeNode): TreeNode | null => {
    const children = x.children.map(walk).filter((c): c is TreeNode => c !== null);
    return keep(x) || children.length > 0 ? { ...x, children } : null;
  };
  return walk(n) ?? { ...n, children: [] };
}
