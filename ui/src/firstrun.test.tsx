import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { connectMenuCommands } from "./Shell";
import { ConnectHint, connectCommands, CopyCommand, DemoRibbon, EnableHint, Welcome } from "./firstrun";
import { money, usd } from "./format";
import type { RunSummary, Setup } from "./api";

function mockFetch(routes: Record<string, unknown>) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init?: RequestInit) => {
      calls.push(`${init?.method ?? "GET"} ${url}`);
      const body = routes[url];
      if (body === undefined) return new Response("{}", { status: 404 });
      return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
    }),
  );
  return calls;
}

afterEach(() => vi.unstubAllGlobals());

describe("money and usd", () => {
  it("shows a real zero as $0.00 and a missing value as –", () => {
    expect(money(0)).toBe("$0.00");
    expect(money(undefined)).toBe("–");
    expect(money(null)).toBe("–");
    expect(money(-1)).toBe("–");
    expect(money(Number.NaN)).toBe("–");
    expect(money(0.004)).toBe("$0.0040");
    expect(money(12.5)).toBe("$12.50");
    // usd keeps zero as unknown (runtime estimates, unpriced runs).
    expect(usd(0)).toBe("–");
    expect(usd(1)).toBe("$1.00");
  });
});

describe("CopyCommand and EnableHint", () => {
  it("copies the command and says so", async () => {
    const writeText = vi.fn(async () => undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    render(<EnableHint e={{ text: "Connect an agent", command: "swarmwatch wrap -- claude" }} />);
    expect(screen.getByText("Enable:")).toBeTruthy();
    expect(screen.getByText("swarmwatch wrap -- claude")).toBeTruthy();
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: /Copy/ }));
    });
    expect(writeText).toHaveBeenCalledWith("swarmwatch wrap -- claude");
    expect(screen.getByRole("button", { name: /Copy/ }).textContent).toBe("Copied");
  });

  it("selects the text when the clipboard is unavailable", async () => {
    Object.defineProperty(navigator, "clipboard", { value: { writeText: () => Promise.reject(new Error("denied")) }, configurable: true });
    render(<CopyCommand command="swarmwatch demo" />);
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: /Copy/ }));
    });
    expect(screen.getByText(/press Ctrl\+C/)).toBeTruthy();
  });
});

describe("connect commands", () => {
  const def: Setup = { demo: false, otlp_grpc: "127.0.0.1:4317", otlp_http: "127.0.0.1:4318", ingest_token: false };
  it("use the plain commands on the default ports", () => {
    expect(connectCommands("claude", def).main).toBe("swarmwatch wrap -- claude");
    expect(connectCommands("claude", def).alt?.command).toBe('eval "$(swarmwatch env claude-code)"');
    expect(connectCommands("copilot", def).main).toBe("swarmwatch wrap -- copilot");
  });
  it("name non-default receivers", () => {
    const s = { ...def, otlp_grpc: "127.0.0.1:14317", otlp_http: "127.0.0.1:14318" };
    expect(connectCommands("claude", s).main).toBe("swarmwatch wrap -grpc http://127.0.0.1:14317 -- claude");
    expect(connectCommands("copilot", s).alt?.command).toBe('eval "$(swarmwatch env -http http://127.0.0.1:14318 copilot-cli)"');
    expect(connectCommands("otel", s).main).toBe("export OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:14318");
  });
  it("use the advertised URLs, https included", () => {
    const s: Setup = { ...def, otlp_grpc_url: "https://hub.example.lan:4317", otlp_http_url: "https://hub.example.lan:4318", reach: "advertised" };
    expect(connectCommands("claude", s).main).toBe("swarmwatch wrap -grpc https://hub.example.lan:4317 -- claude");
    expect(connectCommands("codex", s).main).toBe("swarmwatch env -http https://hub.example.lan:4318 codex");
    expect(connectCommands("otel", s).main).toBe("export OTEL_EXPORTER_OTLP_ENDPOINT=https://hub.example.lan:4318");
    expect(connectMenuCommands(s)[0].cmd).toBe('eval "$(swarmwatch env -grpc https://hub.example.lan:4317 claude-code)"');
    expect(connectMenuCommands(def)[0].cmd).toBe('eval "$(swarmwatch env claude-code)"');
  });
  it("never put a server-supplied URL with shell metacharacters into a command", () => {
    const evil = { ...def, otlp_grpc_url: "https://a$(id)b:4317", otlp_http_url: "https://hub.example.lan:4318;id" };
    for (const rt of ["claude", "codex", "copilot", "gemini", "otel"] as const) {
      const c = connectCommands(rt, evil);
      for (const cmd of [c.main, c.alt?.command ?? ""]) expect(cmd).not.toMatch(/\(id\)|;id/);
    }
    expect(connectMenuCommands(evil)[0].cmd).not.toMatch(/\(id\)/);
  });
  it("ConnectHint follows the server's receivers", async () => {
    mockFetch({ "/api/v1/setup": { ...def, otlp_grpc: "127.0.0.1:14317" } });
    render(<ConnectHint />);
    await screen.findByText("swarmwatch wrap -grpc http://127.0.0.1:14317 -- claude");
  });
});

describe("Welcome", () => {
  const run = { id: "run_1", root_id: "run_1", runtime: "claude-code", agent_name: "main", status: "done", start: "", end: "", turns: 1,
    tool_calls: 0, usage: {}, descendants: 2, tree_usage: {} } as unknown as RunSummary;

  it("says where receivers listen, waits for the first run, and keeps the privacy line", async () => {
    mockFetch({ "/api/v1/setup": { demo: false, otlp_grpc: "127.0.0.1:4317", otlp_http: "127.0.0.1:4318", ingest_token: false } });
    render(<Welcome first={null} />);
    await screen.findByText("http://127.0.0.1:4317");
    expect(screen.getByText(/on this machine/)).toBeTruthy();
    expect(screen.getByText(/Waiting for the first run/)).toBeTruthy();
    expect(screen.getByText(/dropped on ingest/)).toBeTruthy();
    expect(screen.getByText("swarmwatch demo --open")).toBeTruthy();
  });

  it("does not claim this machine for a server listening on every interface", async () => {
    mockFetch({ "/api/v1/setup": { demo: false, otlp_grpc: "127.0.0.1:4317", otlp_grpc_url: "http://127.0.0.1:4317", reach: "unspecified", ingest_token: true } });
    render(<Welcome first={null} />);
    await screen.findByText(/listens on every interface/);
    expect(screen.queryByText(/on this machine/)).toBeNull();
    expect(screen.getByText(/requires an ingest token/)).toBeTruthy();
  });

  it("turns the waiting line into a link to the first run", () => {
    mockFetch({});
    render(<Welcome first={run} onDismiss={() => undefined} />);
    const link = screen.getByRole("link", { name: "main · claude-code" });
    expect(link.getAttribute("href")).toBe("#/runs/run_1");
    expect(screen.getByText(/with 2 subagent runs/)).toBeTruthy();
    expect(screen.queryByText(/Waiting for the first run/)).toBeNull();
  });
});

describe("DemoRibbon", () => {
  it("renders nothing on a real server", async () => {
    const calls = mockFetch({ "/api/v1/setup": { demo: false, ingest_token: false } });
    const { container } = render(<DemoRibbon />);
    await waitFor(() => expect(calls).toContain("GET /api/v1/setup"));
    expect(container.textContent).toBe("");
  });

  it("asks before clearing, then posts the clear", async () => {
    const calls = mockFetch({ "/api/v1/setup": { demo: true, ingest_token: false }, "/api/v1/demo/clear": { status: "stopping" } });
    render(<DemoRibbon />);
    await screen.findByText("Demo data");
    fireEvent.click(screen.getByRole("button", { name: "Clear demo" }));
    expect(calls).not.toContain("POST /api/v1/demo/clear");
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Yes, clear" }));
    });
    expect(calls).toContain("POST /api/v1/demo/clear");
    expect(screen.getByRole("status").textContent).toContain("Demo cleared");
  });
});

describe("Inspection home", () => {
  const tile = {
    key: "queenright", title: "Work finishing", check: "Queenright", question: "Is the colony still producing finished work?",
    status: "unknown", reason: "No recent activity: 2 turns left open, quiet for 3h (abandoned?)", link: "#/runs", facts: [], badge: "Idle",
    enable: { text: "Connect an agent", command: "swarmwatch wrap -- claude" },
  };
  const insp = { at: "2026-11-01T12:00:00Z", window: "24h", status: "unknown", tiles: [tile] };

  it("shows the welcome panel instead of the tiles on an empty database", async () => {
    mockFetch({ "/api/v1/runs?roots=1&limit=1": { runs: [] }, "/api/v1/setup": { demo: false, ingest_token: false }, "/api/v1/inspection?window=24h": insp });
    const { Inspection } = await import("./Inspection");
    render(<Inspection />);
    await screen.findByText("Welcome to swarmwatch");
    expect(screen.queryByText(tile.reason)).toBeNull();
  });

  it("shows tiles with their badge and Enable hint once runs exist", async () => {
    mockFetch({ "/api/v1/runs?roots=1&limit=1": { runs: [{ id: "r" }] }, "/api/v1/inspection?window=24h": insp });
    const { Inspection } = await import("./Inspection");
    render(<Inspection />);
    await screen.findByText(tile.reason);
    expect(screen.queryByText("Welcome to swarmwatch")).toBeNull();
    expect(screen.getByText("Idle")).toBeTruthy();
    expect(screen.getByText("swarmwatch wrap -- claude")).toBeTruthy();
  });
});
