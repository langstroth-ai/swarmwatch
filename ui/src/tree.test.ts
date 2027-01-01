import { buildTree, prune, stats } from "./tree";
import type { Run, Tree } from "./api";

const run = (id: string, start: string, parent = ""): Run => ({
  id,
  root_id: "a",
  parent_id: parent,
  runtime: "claude-code",
  status: "done",
  start,
  end: start,
  turns: 1,
  tool_calls: 0,
  usage: {},
});

describe("buildTree", () => {
  it("nests children by edges, ordered by start time", () => {
    const t: Tree = {
      root_id: "a",
      runs: [run("a", "2026-01-01T00:00:00Z"), run("c", "2026-01-01T00:00:02Z", "a"), run("b", "2026-01-01T00:00:01Z", "a")],
      edges: [
        { from: "a", to: "c", kind: "spawn", evidence: "inferred", confidence: 0.7 },
        { from: "a", to: "b", kind: "spawn", evidence: "trace", confidence: 1 },
      ],
    };
    const n = buildTree(t)!;
    expect(n.children.map((c) => c.run.id)).toEqual(["b", "c"]);
    expect(n.children[1].edge?.evidence).toBe("inferred");
    expect(stats(n)).toEqual({ depth: 1, fanout: 2, runs: 3 });
  });

  it("keeps orphan runs visible and survives cycles", () => {
    const t: Tree = {
      root_id: "a",
      runs: [run("a", "1"), run("b", "2"), run("x", "3")],
      edges: [
        { from: "a", to: "b", kind: "spawn", evidence: "trace", confidence: 1 },
        { from: "b", to: "a", kind: "handoff", evidence: "inferred", confidence: 0.5 },
      ],
    };
    const n = buildTree(t)!;
    expect(stats(n).runs).toBe(3);
  });

  it("returns null without a root", () => {
    expect(buildTree({ root_id: "z", runs: [], edges: [] })).toBeNull();
  });
});

describe("prune", () => {
  it("keeps matches and the path to them, drops the rest", () => {
    const t: Tree = {
      root_id: "a",
      runs: [
        run("a", "2026-01-01T00:00:00Z"),
        run("b", "2026-01-01T00:00:01Z", "a"),
        run("c", "2026-01-01T00:00:02Z", "b"),
        run("d", "2026-01-01T00:00:03Z", "a"),
      ],
      edges: [
        { from: "a", to: "b", kind: "spawn", evidence: "trace", confidence: 1 },
        { from: "b", to: "c", kind: "spawn", evidence: "trace", confidence: 1 },
        { from: "a", to: "d", kind: "spawn", evidence: "trace", confidence: 1 },
      ],
    };
    const n = prune(buildTree(t)!, (x) => x.run.id === "c");
    expect(n.run.id).toBe("a");
    expect(n.children.map((x) => x.run.id)).toEqual(["b"]);
    expect(n.children[0].children.map((x) => x.run.id)).toEqual(["c"]);
    expect(prune(buildTree(t)!, () => false).children).toEqual([]);
  });
});
