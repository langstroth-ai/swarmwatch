import { classify, stepsForTurn, tokenParts } from "./turnsteps";
import type { Span, Turn } from "./api";

const T = (s: number) => new Date(Date.UTC(2026, 0, 1, 0, 0, 0, s)).toISOString();
const span = (id: string, parent: string, kind: Span["kind"], name: string, s: number, e: number, extra: Partial<Span> = {}): Span => ({
  trace_id: "t1",
  span_id: id,
  parent_span_id: parent || undefined,
  name,
  kind,
  runtime: "claude-code",
  start: T(s),
  end: T(e),
  usage: {},
  ...extra,
});

// Shaped like a Claude Code turn: an interaction span, model calls, an
// Agent tool call with a blocked-on-user wait and an execution span inside.
const spans: Span[] = [
  span("turn1", "", "invoke_agent", "claude_code.interaction", 0, 6800),
  span("llm1", "turn1", "chat", "claude_code.llm_request", 45, 2300, {
    model: "claude-haiku-5-5",
    usage: { input_tokens: 2, output_tokens: 340, cache_read_tokens: 11383, cache_write_tokens: 12377 },
  }),
  span("tool1", "turn1", "execute_tool", "claude_code.tool", 1800, 3300, { tool_name: "Agent" }),
  span("wait1", "tool1", "other", "claude_code.tool.blocked_on_user", 1800, 1800, { attributes: { decision: "accept" } }),
  span("exec1", "tool1", "other", "claude_code.tool.execution", 1801, 3300),
  span("mcp1", "turn1", "execute_tool", "claude_code.tool", 3400, 3500, { tool_name: "mcp__github__list_issues", status_error: true }),
  span("turn2", "", "invoke_agent", "claude_code.interaction", 7000, 8000),
  span("llm2", "turn2", "chat", "claude_code.llm_request", 7010, 7900, { model: "m" }),
];

const turn = (id: string, start: number, extra: Partial<Turn> = {}): Turn => ({
  id,
  run_id: "run_a",
  runtime: "claude-code",
  seq: 1,
  start: T(start),
  tool_calls: 0,
  model_calls: 0,
  usage: {},
  ...extra,
});

describe("stepsForTurn", () => {
  it("keeps only the turn's own spans, in start order, with nesting and offsets", () => {
    const { steps, other } = stepsForTurn(spans, turn("turn1", 0), 2);
    expect(steps.map((s) => [s.kind, s.label, s.depth])).toEqual([
      ["llm", "claude-haiku-5-5", 0],
      ["tool", "Agent", 0],
      ["wait", "blocked on user", 1],
      ["mcp", "list_issues", 0],
    ]);
    expect(other).toBe(1); // the execution span inside the tool call
    expect(steps[1].offsetMs).toBe(1800);
    expect(steps[1].durationMs).toBe(1500);
    expect(steps[2].detail).toBe("accepted");
    expect(steps[3].detail).toBe("github");
    expect(steps[3].failed).toBe(true);
  });

  it("uses swarmwatch.turn.id when the source sets one", () => {
    const s = [span("x", "", "invoke_agent", "turn", 0, 10, { attributes: { "swarmwatch.turn.id": "T-9" } }), span("y", "x", "chat", "c", 1, 2)];
    expect(stepsForTurn(s, turn("T-9", 0), 2).steps).toHaveLength(1);
  });

  it("falls back to every span when a run's only turn matches none", () => {
    const s = [span("y", "", "chat", "c", 1, 2), span("z", "", "execute_tool", "Read", 3, 4, { tool_name: "Read" })];
    expect(stepsForTurn(s, turn("prompt:abc", 0), 1).steps).toHaveLength(2);
    expect(stepsForTurn(s, turn("prompt:abc", 0), 3).steps).toHaveLength(0);
  });
});

describe("classify", () => {
  it("never surfaces attribute values beyond known enums", () => {
    expect(classify(span("w", "", "other", "x.blocked_on_user", 0, 0, { attributes: { decision: "something free-form" } }))).toEqual({
      kind: "wait",
      label: "blocked on user",
      detail: undefined,
    });
    expect(classify(span("o", "", "other", "claude_code.tool.execution", 0, 0))).toBeNull();
  });
});

describe("tokenParts", () => {
  it("lists reported token types only", () => {
    expect(tokenParts({ input_tokens: 2, cache_read_tokens: 5 })).toEqual([
      { label: "input", n: 2 },
      { label: "cache read", n: 5 },
    ]);
  });
});
