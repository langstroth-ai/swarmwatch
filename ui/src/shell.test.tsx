import { act, render, screen, within } from "@testing-library/react";
import { params, route, withParams } from "./route";
import { nearest } from "./range";
import { ago, setLive, startClock, tickMs } from "./clock";
import { setParams, useLoad, useTimeRange } from "./hooks";
import { subjectLink, Labels } from "./Alerts";
import { Calibration } from "./Calibration";
import { App, sections } from "./App";
import { readTheme } from "./theme";

describe("view state in the URL", () => {
  it("keeps the path and the view state apart", () => {
    expect(route("#/cost?t=7d&by=agent")).toEqual(["cost"]);
    expect(route("#/runs/a%2Fb/c?t=1h")).toEqual(["runs", "a/b", "c"]);
    expect(params("#/cost?t=7d&by=agent").get("by")).toBe("agent");
    expect(params("#/cost").get("t")).toBeNull();
  });
  it("sets and clears keys without touching the rest", () => {
    expect(withParams("#/cost", { t: "7d" })).toBe("#/cost?t=7d");
    expect(withParams("#/cost?t=7d&by=agent", { by: null })).toBe("#/cost?t=7d");
    expect(withParams("", { t: "1h" })).toBe("#/?t=1h");
    expect(withParams("#/agents?agent=a", { agent: "" })).toBe("#/agents");
  });
  it("carries the time range to pages whose links have none", () => {
    location.hash = "#/agents?t=30d";
    function Show() {
      const [r] = useTimeRange();
      return <span>{r}</span>;
    }
    const { unmount } = render(<Show />);
    expect(screen.getByText("30d")).toBeTruthy();
    act(() => {
      history.replaceState(null, "", "#/cost");
      setParams({});
      dispatchEvent(new HashChangeEvent("hashchange"));
    });
    expect(screen.getByText("30d")).toBeTruthy();
    unmount();
  });
});

describe("time range", () => {
  it("maps a range to the nearest supported one, never shorter on a tie", () => {
    expect(nearest("24h", ["7d", "30d"])).toBe("7d");
    expect(nearest("15m", ["7d", "30d"])).toBe("7d");
    expect(nearest("30d", ["7d", "30d"])).toBe("30d");
    expect(nearest("6h", ["1h", "24h"])).toBe("24h");
  });
  it("describes freshness coarsely", () => {
    expect(ago(0)).toBe("waiting for data");
    expect(ago(1000, 4000)).toBe("updated just now");
    expect(ago(0 + 1, 23_000)).toBe("updated 20 s ago");
    expect(ago(1, 5 * 60_000)).toBe("updated 5 min ago");
  });
});

describe("one polling clock", () => {
  afterEach(() => vi.useRealTimers());
  it("refreshes pages on shared ticks, and Pause stops them", async () => {
    vi.useFakeTimers();
    const stop = startClock();
    let calls = 0;
    function Poll() {
      const l = useLoad(() => Promise.resolve(++calls), [], 15000);
      return <span>{l.data ?? "-"}</span>;
    }
    const { unmount } = render(<Poll />);
    expect(calls).toBe(1);
    await act(async () => vi.advanceTimersByTime(tickMs * 2));
    expect(calls).toBe(1); // not due yet
    await act(async () => vi.advanceTimersByTime(tickMs));
    expect(calls).toBe(2); // 15 s: due on the third tick
    act(() => setLive(false));
    await act(async () => vi.advanceTimersByTime(tickMs * 10));
    expect(calls).toBe(2);
    act(() => setLive(true)); // resuming refreshes at once
    expect(calls).toBe(3);
    unmount();
    stop();
  });
});

describe("alert labels", () => {
  it("link to their subject", () => {
    expect(subjectLink("run_id", "r2", { run_id: "r2", root_id: "r1" })).toBe("#/runs/r1/r2");
    expect(subjectLink("run_id", "r1", { run_id: "r1" })).toBe("#/runs/r1");
    expect(subjectLink("agent", "a b", {})).toBe("#/agents?agent=a%20b");
    expect(subjectLink("endpoint", "gpu:8080", {})).toBe("#/health?endpoint=gpu%3A8080");
    expect(subjectLink("host", "h1", {})).toBe("#/hosts?host=h1");
    expect(subjectLink("runtime", "codex", {})).toBeNull();
  });
  it("render as chips, linked where a view exists", () => {
    render(<Labels labels={{ runtime: "codex", agent: "main", signal: "" }} />);
    expect(screen.getByText("codex").closest("a")).toBeNull();
    expect(screen.getByText("main").closest("a")?.getAttribute("href")).toBe("#/agents?agent=main");
    expect(screen.queryByText("signal")).toBeNull();
  });
});

function stubFetch(body: (path: string) => unknown) {
  const seen: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (path: string) => {
      seen.push(path);
      return new Response(JSON.stringify(body(path)), { status: 200, headers: { "Content-Type": "application/json" } });
    }),
  );
  return seen;
}

describe("Calibration", () => {
  afterEach(() => vi.unstubAllGlobals());
  it("loads once per window and settles (no render or fetch loop)", async () => {
    location.hash = "#/calibration?t=24h";
    const empty = { reports: 0, resolved: 0, cells: [], effort: { n: 0 }, judge_agreement: { n: 0 } };
    const seen = stubFetch((p) =>
      p.startsWith("/api/v1/calibration") ? { window: "7d", min_n: 30, series: { live: empty, offline: empty } } : { accuracy: [], claims: [] },
    );
    let renders = 0;
    function Counted() {
      renders++;
      return <Calibration />;
    }
    render(<Counted />);
    await screen.findByText(/No live outcomes yet/);
    await new Promise((r) => setTimeout(r, 50));
    expect(seen.filter((p) => p.startsWith("/api/v1/calibration"))).toEqual(["/api/v1/calibration?window=7d"]);
    expect(seen.filter((p) => p.startsWith("/api/v1/claims"))).toHaveLength(1);
    expect(renders).toBeLessThan(5);
    expect(screen.getByText(/nearest window calibration supports/)).toBeTruthy();
  });
});

describe("App shell", () => {
  afterEach(() => vi.unstubAllGlobals());
  it("groups navigation into seven sections and marks the current one", async () => {
    stubFetch(() => ({ endpoints: [], hosts: [], at: "", from: "", mode: "none", authenticated: false }));
    location.hash = "#/hosts?t=7d";
    render(<App />);
    expect(sections).toHaveLength(7);
    const nav = screen.getByRole("navigation", { name: "Sections" });
    const links = within(nav).getAllByRole("link");
    expect(links.map((a) => a.textContent)).toEqual(["Home", "Runs", "Agents", "Cost", "Infrastructure", "Behaviour", "Alerts"]);
    expect(within(nav).getByText("Infrastructure").getAttribute("aria-current")).toBe("page");
    expect(within(nav).getByText("Cost").getAttribute("href")).toBe("#/cost?t=7d");
    const sub = screen.getByRole("navigation", { name: "Infrastructure" });
    expect(within(sub).getByText("Hosts").getAttribute("aria-current")).toBe("page");
    await screen.findByText(/No hosts known yet/);
  });
  it("cycles the theme Auto, Light, Dark and remembers it", () => {
    stubFetch(() => ({ endpoints: [], hosts: [], at: "", from: "", mode: "none", authenticated: false }));
    location.hash = "#/alerts";
    render(<App />);
    const btn = screen.getByRole("button", { name: /^Theme: Auto/ });
    act(() => btn.click());
    expect(document.documentElement.dataset.theme).toBe("light");
    expect(readTheme()).toBe("light");
    act(() => screen.getByRole("button", { name: /^Theme: Light/ }).click());
    expect(document.documentElement.dataset.theme).toBe("dark");
    act(() => screen.getByRole("button", { name: /^Theme: Dark/ }).click());
    expect(document.documentElement.hasAttribute("data-theme")).toBe(false);
    expect(readTheme()).toBe("auto");
  });
});
