import { act, fireEvent, render, screen } from "@testing-library/react";
import { HealthStrip, fingerprint, healthSummary } from "./RunList";
import { TurnDrawer } from "./TurnDrawer";
import type { RunSummary, Span, Turn } from "./api";

const summary = (extra: Partial<RunSummary>): RunSummary => ({
  id: "run_a",
  root_id: "run_a",
  runtime: "claude-code",
  agent_name: "main",
  status: "done",
  start: "2026-01-01T00:00:00Z",
  end: "2026-01-01T00:00:07Z",
  turns: 1,
  tool_calls: 2,
  usage: {},
  descendants: 0,
  tree_usage: {},
  ...extra,
});

describe("run list fingerprint and health", () => {
  it("names what a root spawned", () => {
    expect(fingerprint(summary({}))).toBe("");
    expect(fingerprint(summary({ descendants: 2, subagents: [{ name: "general-purpose", count: 2 }] }))).toBe(
      "→ 2 subagents: general-purpose ×2",
    );
    expect(
      fingerprint(
        summary({
          descendants: 4,
          subagents: [
            { name: "a", count: 2 },
            { name: "b", count: 1 },
            { name: "c", count: 1 },
          ],
        }),
      ),
    ).toBe("→ 4 subagents: a ×2, b +1 more");
  });

  it("describes the strip in words, failures first, with glyphs not colour alone", () => {
    expect(healthSummary({ done: 2, error: 1 })).toBe("3 runs: 1 error, 2 done");
    const { container } = render(
      <HealthStrip r={summary({ health: { counts: { done: 2, error: 1 }, cells: ["done", "error", "done"] } })} />,
    );
    expect(screen.getByRole("img").getAttribute("aria-label")).toBe("3 runs: 1 error, 2 done");
    expect(container.querySelectorAll(".cell")).toHaveLength(3);
    expect(container.querySelector(".cell-error")!.textContent).toBe("✕");
    expect(screen.getByText("1 ✕")).toBeTruthy();
  });
});

describe("TurnDrawer", () => {
  const turn: Turn = {
    id: "turn1",
    run_id: "run_a",
    runtime: "claude-code",
    seq: 1,
    outcome: "success",
    start: "2026-01-01T00:00:00.000Z",
    duration_ms: 3000,
    tool_calls: 1,
    model_calls: 1,
    usage: { input_tokens: 10, output_tokens: 5, cache_read_tokens: 100 },
  };
  const spans: Span[] = [
    { trace_id: "t", span_id: "turn1", name: "interaction", kind: "invoke_agent", runtime: "claude-code", start: turn.start!, end: "2026-01-01T00:00:03.000Z", usage: {} },
    { trace_id: "t", span_id: "c1", parent_span_id: "turn1", name: "llm", kind: "chat", model: "m-1", runtime: "claude-code", start: "2026-01-01T00:00:00.100Z", end: "2026-01-01T00:00:01.400Z", usage: { input_tokens: 10, output_tokens: 5 } },
    { trace_id: "t", span_id: "x1", parent_span_id: "turn1", name: "tool", kind: "execute_tool", tool_name: "Read", runtime: "claude-code", start: "2026-01-01T00:00:01.500Z", end: "2026-01-01T00:00:02.000Z", usage: {} },
  ];

  beforeEach(() => {
    vi.stubGlobal("fetch", (url: string) =>
      Promise.resolve(
        new Response(
          JSON.stringify(
            url.includes("/spans")
              ? { spans }
              : { records: [{ id: "r1", turn_id: "turn1", billing_model: "metered", model: "m-1", quantity: 15, unit: "tokens", amount_usd: 0.002, source: "prices-v1" }] },
          ),
          { status: 200 },
        ),
      ),
    );
  });
  afterEach(() => vi.unstubAllGlobals());

  it("lists steps and ledger rows, closes on Escape and keeps focus inside", async () => {
    const onClose = vi.fn();
    const opener = document.createElement("button");
    document.body.appendChild(opener);
    opener.focus();
    const { unmount } = render(<TurnDrawer turn={turn} runId="run_a" agent="main" runTurns={1} onClose={onClose} />);
    const dialog = screen.getByRole("dialog");
    expect(dialog.getAttribute("aria-modal")).toBe("true");
    expect(screen.getByRole("heading", { name: "Turn 1 of main" })).toBeTruthy();
    const close = screen.getByRole("button", { name: "Close turn details" });
    expect(document.activeElement).toBe(close);
    expect(await screen.findByText("m-1", { selector: "strong" })).toBeTruthy();
    expect(screen.getByText("Read")).toBeTruthy();
    expect(await screen.findByText("$0.0020")).toBeTruthy();
    // Tab from the last focusable wraps to the first (the only one here is ×).
    fireEvent.keyDown(close, { key: "Tab" });
    expect(document.activeElement).toBe(close);
    fireEvent.keyDown(dialog, { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);
    act(() => unmount());
    expect(document.activeElement).toBe(opener);
  });
});
