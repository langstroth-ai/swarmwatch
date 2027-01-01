import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { hostLabel, runMeta } from "./RunList";
import { since } from "./format";
import type { HostView, RunSummary } from "./api";

function mockFetch(routes: Record<string, unknown>) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string) => {
      calls.push(url);
      const body = routes[url];
      if (body === undefined) return new Response("{}", { status: 404 });
      return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
    }),
  );
  return calls;
}

afterEach(() => {
  vi.unstubAllGlobals();
  location.hash = "";
});

const run = (extra: Partial<RunSummary>): RunSummary => ({
  id: "run_a",
  root_id: "run_a",
  runtime: "codex",
  agent_name: "main",
  status: "done",
  start: new Date(Date.now() - 5 * 60_000).toISOString(),
  end: new Date().toISOString(),
  turns: 1,
  tool_calls: 0,
  usage: {},
  descendants: 0,
  tree_usage: {},
  ...extra,
});

describe("run row labels", () => {
  it("names the machine, with +N when the tree ran elsewhere too", () => {
    expect(hostLabel({})).toBe("");
    expect(hostLabel({ host: "box" })).toBe("box");
    expect(hostLabel({ host: "box", hosts: ["box", "gpu", "edge"] })).toBe("box +2");
  });
  it("tells rows apart by runtime, model and host, never content", () => {
    expect(runMeta({ runtime: "codex", models: ["gpt-oss-20b"], host: "home-server" })).toEqual([
      "codex",
      "gpt-oss-20b",
      "home-server",
    ]);
    expect(runMeta({ runtime: "claude-code" })).toEqual(["claude-code"]);
  });
  it("formats compact relative times", () => {
    const now = Date.parse("2026-11-22T12:00:00Z");
    expect(since("2026-11-22T11:59:40Z", now)).toBe("just now");
    expect(since("2026-11-22T11:48:00Z", now)).toBe("12m ago");
    expect(since("2026-11-22T09:00:00Z", now)).toBe("3h ago");
    expect(since("2026-11-19T12:00:00Z", now)).toBe("3d ago");
    expect(since(undefined)).toBe("–");
  });
});

describe("RunList", () => {
  const hosts = { at: "", hosts: [{ host: "home-server", host_id: "home-server", run_count: 1, turns_24h: 1 }] };
  it("hides test runs by default and shows them on request, in the URL", async () => {
    const calls = mockFetch({
      "/api/v1/runs?roots=1&limit=200&tests=0": { runs: [run({ host: "home-server", hosts: ["home-server"], models: ["gpt-oss-20b"] })] },
      "/api/v1/runs?roots=1&limit=200": { runs: [run({}), run({ id: "run_t", runtime: "helm-test-agent", agent_name: "helm-test", test: true })] },
      "/api/v1/hosts": hosts,
    });
    const { RunList } = await import("./RunList");
    render(<RunList />);
    await screen.findByText("codex · gpt-oss-20b · home-server");
    expect(calls).toContain("/api/v1/runs?roots=1&limit=200&tests=0");
    // Host column and filter.
    expect(screen.getAllByText("home-server").length).toBeGreaterThan(0);
    await act(async () => fireEvent.click(screen.getByLabelText("Show test runs")));
    await screen.findByText("helm-test");
    expect(location.hash).toContain("tests=1");
  });

  it("filters by host through the URL", async () => {
    location.hash = "#/runs?host=home-server";
    const calls = mockFetch({
      "/api/v1/runs?roots=1&limit=200&host=home-server&tests=0": { runs: [run({ host: "home-server" })] },
      "/api/v1/hosts": hosts,
    });
    const { RunList } = await import("./RunList");
    render(<RunList />);
    await waitFor(() => expect(calls).toContain("/api/v1/runs?roots=1&limit=200&host=home-server&tests=0"));
    const select = (await screen.findByRole("combobox")) as HTMLSelectElement;
    expect(select.value).toBe("home-server");
  });
});

describe("Hosts page", () => {
  const h: HostView = {
    host: "home-server",
    host_id: "home-server",
    online: false,
    known: false,
    last_run: new Date(Date.now() - 60_000).toISOString(),
    agents: ["main (codex)"],
    turns_24h: 2,
    open_turns: 0,
    stalled: 0,
    runs: [{ id: "run_a", root_id: "run_a", agent: "main (codex)", runtime: "codex", status: "done", start: new Date().toISOString() }],
    run_count: 3,
    endpoints: ["home-gptoss"],
  };
  it("lists a host seen only in run data, with its runs and endpoints", async () => {
    mockFetch({ "/api/v1/hosts": { at: "", hosts: [h] } });
    const { Hosts } = await import("./Health");
    render(<Hosts />);
    const card = (await screen.findByRole("heading", { name: /home-server/ })).closest("li")!;
    const c = within(card as HTMLElement);
    expect(c.getByText("no heartbeat")).toBeTruthy();
    expect(c.getByRole("link", { name: "home-gptoss" }).getAttribute("href")).toBe("#/health?endpoint=home-gptoss");
    expect(c.getByRole("link", { name: "All 3 runs on this host" }).getAttribute("href")).toBe("#/runs?host=home-server");
    expect(c.getByRole("link", { name: "main (codex)" }).getAttribute("href")).toBe("#/runs/run_a");
    expect(card.querySelector(".host-names")).toBeNull(); // no source, no other names: no line
  });
  it("labels how each host's name was decided and lists its other names", async () => {
    mockFetch({
      "/api/v1/hosts": {
        at: "",
        hosts: [
          { ...h, host: "work-laptop", host_id: "work-laptop", source: "alias", aliases: ["MacBook-Air-3"] },
          { ...h, host: "ci-runner", host_id: "ci-runner", source: "token" },
          { ...h, host: "studio", host_id: "studio", source: "sender" },
        ],
      },
    });
    const { Hosts } = await import("./Health");
    render(<Hosts />);
    const card = (name: string) => within((screen.getAllByRole("heading", { name: new RegExp(name) })[0].closest("li") as HTMLElement));
    await screen.findByRole("heading", { name: /work-laptop/ });
    expect(card("work-laptop").getByText("name from an alias · also seen as MacBook-Air-3")).toBeTruthy();
    expect(card("ci-runner").getByText("name from the ingest token")).toBeTruthy();
    expect(card("studio").getByText("name from the sender")).toBeTruthy();
  });
  it("focuses a host linked by one of its other names", async () => {
    const { hostMatches } = await import("./Health");
    const row = { ...h, host: "work-laptop", host_id: "work-laptop", aliases: ["MacBook-Air-3"] };
    expect(hostMatches(row, "macbook-air-3")).toBe(true);
    expect(hostMatches(row, "work-laptop")).toBe(true);
    expect(hostMatches(row, "other")).toBe(false);
    expect(hostMatches(row, null)).toBe(false);
  });
});

describe("Overview tiles", () => {
  it("heads each tile with a short title, the question as subtitle and the bee word as a caption", async () => {
    const tile = {
      key: "brood", title: "Failures", check: "Brood pattern", question: "Is any agent failing?", status: "ok",
      reason: "9 of 9 turns succeeded", link: "#/agents", facts: [],
    };
    mockFetch({
      "/api/v1/runs?roots=1&limit=1": { runs: [{ id: "r" }] },
      "/api/v1/inspection?window=24h": { at: "2026-11-01T12:00:00Z", window: "24h", status: "ok", tiles: [tile] },
    });
    const { Inspection } = await import("./Inspection");
    render(<Inspection />);
    const h = await screen.findByRole("heading", { level: 3 });
    expect(h.textContent).toBe("Failuresbrood pattern");
    expect(screen.getByText("Is any agent failing?").className).toContain("tile-question");
  });
});
