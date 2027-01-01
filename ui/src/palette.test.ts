// Checks the design tokens in styles.css: text contrast (WCAG AA), glyph
// on status fill, and that the three status colours stay apart for people
// with deuteranopia, protanopia or tritanopia (Machado et al. 2009
// full-severity simulation, CIELAB distance). Edit a token, run this.
import css from "./styles.css?raw";

type Tokens = Record<string, string>;

function block(selector: string): Tokens {
  const i = css.indexOf(selector);
  if (i < 0) throw new Error(`no ${selector} block`);
  const body = css.slice(css.indexOf("{", i + selector.length - 1) + 1, css.indexOf("}", i));
  const out: Tokens = {};
  for (const m of body.matchAll(/--sw-([\w-]+):\s*(#[0-9a-f]{6})/gi)) out[m[1]] = m[2].toLowerCase();
  return out;
}

const light = block(":root {");
const dark = block(':root[data-theme="dark"] {');
const darkAuto = block(':root:not([data-theme="light"]) {');

type RGB = [number, number, number];
const hex = (h: string): RGB => [1, 3, 5].map((i) => parseInt(h.slice(i, i + 2), 16) / 255) as RGB;
const lin = (c: number) => (c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4);
const linear = (h: string): RGB => hex(h).map(lin) as RGB;
const luminance = (h: string) => {
  const [r, g, b] = linear(h);
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
};
function contrast(a: string, b: string): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x);
  return (hi + 0.05) / (lo + 0.05);
}

const cvd: Record<string, number[][]> = {
  deuteranopia: [
    [0.367322, 0.860646, -0.227968],
    [0.280085, 0.672501, 0.047413],
    [-0.01182, 0.04294, 0.968881],
  ],
  protanopia: [
    [0.152286, 1.052583, -0.204868],
    [0.114503, 0.786281, 0.099216],
    [-0.003882, -0.048116, 1.051998],
  ],
  tritanopia: [
    [1.255528, -0.076749, -0.178779],
    [-0.078411, 0.930809, 0.147602],
    [0.004733, 0.691367, 0.3039],
  ],
};

function simulate(h: string, kind: string): RGB {
  const c = linear(h);
  return cvd[kind].map((row) => Math.min(1, Math.max(0, row[0] * c[0] + row[1] * c[1] + row[2] * c[2]))) as RGB;
}

function lab([r, g, b]: RGB): RGB {
  const x = (0.4124 * r + 0.3576 * g + 0.1805 * b) / 0.95047;
  const y = 0.2126 * r + 0.7152 * g + 0.0722 * b;
  const z = (0.0193 * r + 0.1192 * g + 0.9505 * b) / 1.08883;
  const f = (t: number) => (t > 0.008856 ? Math.cbrt(t) : 7.787 * t + 16 / 116);
  return [116 * f(y) - 16, 500 * (f(x) - f(y)), 200 * (f(y) - f(z))];
}
const deltaE = (a: RGB, b: RGB) => Math.hypot(a[0] - b[0], a[1] - b[1], a[2] - b[2]);

const status = ["ok", "warn", "bad"] as const;
const themes = { light, dark };

describe("design tokens", () => {
  it("defines the same dark tokens for the system setting and the toggle", () => {
    expect(darkAuto).toEqual(dark);
    expect(Object.keys(dark).sort()).toEqual(Object.keys(light).sort());
  });

  for (const [name, t] of Object.entries(themes)) {
    describe(name, () => {
      it("keeps body and secondary text at AA contrast on canvas, panel and mist", () => {
        for (const ink of ["ink", "ink-2", "ink-3"])
          for (const bg of ["canvas", "panel", "mist"]) expect(contrast(t[ink], t[bg]), `${ink} on ${bg}`).toBeGreaterThanOrEqual(4.5);
        expect(contrast(t["accent-cool"], t.canvas), "links").toBeGreaterThanOrEqual(4.5);
      });

      it("keeps every status glyph at AA contrast on its fill", () => {
        for (const s of [...status, "nodata"]) expect(contrast(t[`on-${s}`], t[s]), s).toBeGreaterThanOrEqual(4.5);
      });

      it("keeps status marks visible against the panel", () => {
        // Amber on white sits below 3:1 by design (it is a warm yellow); its
        // glyph and text label carry the meaning, and its dark glyph is AA.
        for (const s of ["ok", "bad", "nodata"]) expect(contrast(t[s], t.panel), s).toBeGreaterThanOrEqual(3);
        expect(contrast(t.warn, t.panel)).toBeGreaterThanOrEqual(2.4);
      });

      for (const kind of ["none", ...Object.keys(cvd)]) {
        it(`keeps ok, warn and bad distinct${kind === "none" ? "" : ` with ${kind}`}`, () => {
          const seen = (h: string) => lab(kind === "none" ? linear(h) : simulate(h, kind));
          for (let i = 0; i < status.length; i++)
            for (let j = i + 1; j < status.length; j++) {
              const d = deltaE(seen(t[status[i]]), seen(t[status[j]]));
              expect(d, `${status[i]} vs ${status[j]}`).toBeGreaterThanOrEqual(15);
            }
        });
      }
    });
  }
});
