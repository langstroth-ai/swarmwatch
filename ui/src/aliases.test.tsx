import { act, render, screen } from "@testing-library/react";
import { AgentName, aliasOf, isPseudonymLabel, setAlias } from "./aliases";

// A Map-backed localStorage: some Node versions shadow jsdom's with their
// own, which has no methods unless a file is configured.
const store = new Map<string, string>();
Object.defineProperty(window, "localStorage", {
  configurable: true,
  value: {
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => void store.set(k, v),
    removeItem: (k: string) => void store.delete(k),
  },
});

describe("agent aliases", () => {
  it("recognises Ligus pseudonym labels only", () => {
    expect(isPseudonymLabel("agent-3f2a9c")).toBe(true);
    expect(isPseudonymLabel("primary")).toBe(false);
    expect(isPseudonymLabel("agent-3F2A9C")).toBe(false);
    expect(isPseudonymLabel("coder")).toBe(false);
  });

  it("shows a local alias, keeps the label on hover, and stores it in this browser only", () => {
    expect(aliasOf({}, "agent-3f2a9c")).toBe("agent-3f2a9c");
    expect(aliasOf({}, undefined)).toBe("–");
    render(<AgentName label="agent-3f2a9c" />);
    expect(screen.getByText("agent-3f2a9c")).toBeTruthy();
    act(() => setAlias("agent-3f2a9c", "  reviewer bot  "));
    const el = screen.getByText("reviewer bot");
    expect(el.getAttribute("title")).toContain("agent-3f2a9c");
    expect(JSON.parse(window.localStorage.getItem("swarmwatch.agent-aliases.v1")!)).toEqual({ "agent-3f2a9c": "reviewer bot" });
    act(() => setAlias("agent-3f2a9c", ""));
    expect(screen.getByText("agent-3f2a9c")).toBeTruthy();
  });
});
