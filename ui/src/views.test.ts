import { route } from "./route";
import { ms, pct, rel } from "./format";
import { flatten, buildTree, timeRange } from "./tree";
import type { Run } from "./api";

describe("route", () => {
  it("splits and decodes hash routes", () => {
    expect(route("")).toEqual([]);
    expect(route("#/")).toEqual([]);
    expect(route("#/runs/abc/def")).toEqual(["runs", "abc", "def"]);
    expect(route("#/runs/a%2Fb")).toEqual(["runs", "a/b"]);
    expect(route("#/runs/%E0%A4%A")).toEqual(["runs", "%E0%A4%A"]);
  });
});

describe("format", () => {
  it("formats durations, ratios and relative times", () => {
    expect(ms(undefined)).toBe("–");
    expect(ms(-1)).toBe("–");
    expect(ms(250)).toBe("250 ms");
    expect(ms(90_000)).toBe("1m 30s");
    expect(ms(3_900_000)).toBe("1h 5m");
    expect(pct(-1)).toBe("–");
    expect(pct(0.645)).toBe("65%");
    expect(rel(new Date(2000).toISOString(), 1000)).toBe("in 1.0 s");
    expect(rel(new Date(0).toISOString(), 60_000)).toBe("1m 0s ago");
  });
});

describe("timeline helpers", () => {
  const run = (id: string, start: string, end: string): Run => ({
    id, root_id: "a", runtime: "x", status: "done", start, end, turns: 0, tool_calls: 0, usage: {},
  });
  it("flattens depth-first and spans every run", () => {
    const runs = [run("a", "2026-01-01T00:00:00Z", "2026-01-01T00:10:00Z"), run("b", "2026-01-01T00:01:00Z", "2026-01-01T00:20:00Z")];
    const root = buildTree({ root_id: "a", runs, edges: [{ from: "a", to: "b", kind: "spawn", evidence: "trace", confidence: 1 }] })!;
    expect(flatten(root).map((n) => n.run.id)).toEqual(["a", "b"]);
    const [lo, hi] = timeRange(runs);
    expect(hi - lo).toBe(20 * 60_000);
  });
});
