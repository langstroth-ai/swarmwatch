import { render, screen } from "@testing-library/react";
import { Account } from "./Account";
import { csrfHeaders, loginURL, onUnauthorized } from "./auth";

describe("auth helpers", () => {
  it("builds a login URL that returns to the current view", () => {
    expect(loginURL({ pathname: "/", search: "", hash: "#/runs/a b" })).toBe("/auth/login?next=%2F%23%2Fruns%2Fa%20b");
  });
  it("redirects to sign in on 401 only, once", () => {
    const went: string[] = [];
    expect(onUnauthorized(200, (u) => went.push(u))).toBe(false);
    expect(onUnauthorized(403, (u) => went.push(u))).toBe(false);
    expect(onUnauthorized(401, (u) => went.push(u))).toBe(true);
    expect(onUnauthorized(401, (u) => went.push(u))).toBe(false);
    expect(went).toHaveLength(1);
    expect(went[0]).toMatch(/^\/auth\/login\?next=/);
  });
  it("adds the CSRF token only when the session has one", () => {
    expect(csrfHeaders(null, { A: "1" })).toEqual({ A: "1" });
    expect(csrfHeaders({ mode: "token", authenticated: true, csrf: "c" })).toEqual({ "X-CSRF-Token": "c" });
  });
});

describe("Account", () => {
  it("renders nothing in auth mode none", () => {
    const { container } = render(<Account who={{ mode: "none", authenticated: false }} />);
    expect(container.innerHTML).toBe("");
  });
  it("shows the role and a sign-out form carrying the CSRF token", () => {
    const { container } = render(
      <Account who={{ mode: "token", authenticated: true, role: "editor", actor: "act_1", csrf: "tok", logout: true }} />,
    );
    expect(screen.getByText("editor")).toBeTruthy();
    const form = container.querySelector("form")!;
    expect(form.getAttribute("method")).toBe("post");
    expect(form.getAttribute("action")).toBe("/auth/logout");
    expect((form.querySelector('input[name="csrf"]') as HTMLInputElement).value).toBe("tok");
    expect(screen.getByRole("button", { name: "Sign out" })).toBeTruthy();
  });
  it("offers no sign-out behind a proxy (the proxy owns the session)", () => {
    const { container } = render(<Account who={{ mode: "proxy", authenticated: true, role: "viewer" }} />);
    expect(container.querySelector("form")).toBeNull();
  });
});
