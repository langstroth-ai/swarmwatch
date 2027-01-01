import { render, screen } from "@testing-library/react";
import { callFacts, callsBySpan, servedBy } from "./turnsteps";
import { GatewayCalls } from "./Health";
import { TurnDrawer } from "./TurnDrawer";
import { ms } from "./format";
import type { CallStats, InferenceCall, Span, Turn } from "./api";

const call: InferenceCall = {
  trace_id: "t",
  span_id: "g1",
  parent_span_id: "c1",
  start: "2026-01-01T00:00:00.200Z",
  duration_ms: 1100,
  gateway: "rdnagw",
  gateway_host: "gpu-desktop",
  worker: "gpu-desktop-worker",
  operation: "chat",
  model: "gpt-oss-20b",
  route: "chat",
  outcome: "ok",
  retries: 1,
  ttft_ms: 210,
  input_tokens: 1200,
  output_tokens: 80,
  for_span_id: "c1",
};

describe("gateway call wording", () => {
  it("names the worker, its machine when known, and the gateway", () => {
    expect(servedBy(call)).toBe("served by gpu-desktop-worker via rdnagw on gpu-desktop");
    expect(servedBy({ ...call, endpoint: "gpu-desk", host: "gpu-desktop" })).toBe("served by gpu-desktop-worker on gpu-desktop via rdnagw");
    expect(callFacts(call, ms)).toEqual(["route chat", "TTFT 210 ms", "1 retry"]);
    expect(callFacts({ ...call, outcome: "upstream_error", retries: 0 }, ms)).toEqual(["route chat", "TTFT 210 ms", "upstream_error"]);
    expect(callsBySpan([call, { ...call, span_id: "g2", for_span_id: undefined }]).get("t/c1")).toHaveLength(1);
  });
});

describe("GatewayCalls", () => {
  it("summarises calls with routes, outcomes and the latest calls", () => {
    const c: CallStats = {
      calls: 3,
      failed: 1,
      input_tokens: 3600,
      output_tokens: 240,
      ttft_ms: { n: 3, p50: 210, p95: 900 },
      duration_ms: { n: 3, p50: 1100, p95: 2000 },
      routes: [{ name: "chat", count: 3 }],
      outcomes: [
        { name: "ok", count: 2 },
        { name: "upstream_error", count: 1 },
      ],
      gateways: ["rdnagw"],
      workers: ["gpu-desktop-worker"],
      recent: [call],
    };
    render(<GatewayCalls c={c} />);
    expect(screen.getByText("3 (1 failed)")).toBeTruthy();
    expect(screen.getByText("210 ms / 900 ms")).toBeTruthy();
    expect(screen.getByText("ok 2, upstream_error 1")).toBeTruthy();
    expect(screen.getByText(/rdnagw · worker gpu-desktop-worker/)).toBeTruthy();
  });
});

describe("TurnDrawer with a gateway", () => {
  const turn: Turn = {
    id: "turn1",
    run_id: "run_a",
    runtime: "codex",
    seq: 1,
    outcome: "success",
    host: "home-server",
    start: "2026-01-01T00:00:00.000Z",
    duration_ms: 3000,
    tool_calls: 0,
    model_calls: 1,
    usage: {},
  };
  const spans: Span[] = [
    { trace_id: "t", span_id: "turn1", name: "turn", kind: "invoke_agent", runtime: "codex", start: turn.start!, end: "2026-01-01T00:00:03.000Z", usage: {} },
    { trace_id: "t", span_id: "c1", parent_span_id: "turn1", name: "llm", kind: "chat", model: "gpt-oss-20b", runtime: "codex", start: "2026-01-01T00:00:00.100Z", end: "2026-01-01T00:00:01.400Z", usage: {} },
  ];
  beforeEach(() => {
    vi.stubGlobal("fetch", (url: string) =>
      Promise.resolve(
        new Response(JSON.stringify(url.includes("/spans") ? { spans } : url.includes("/inference") ? { calls: [call] } : { records: [] }), {
          status: 200,
        }),
      ),
    );
  });
  afterEach(() => vi.unstubAllGlobals());

  it("shows the machine and which worker served the model call", async () => {
    render(<TurnDrawer turn={turn} runId="run_a" agent="main" runTurns={1} onClose={() => undefined} />);
    expect(await screen.findByText(/served by gpu-desktop-worker via rdnagw on gpu-desktop/)).toBeTruthy();
    expect(screen.getByText("home-server")).toBeTruthy();
  });
});
