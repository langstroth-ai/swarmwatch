import { render, screen, within } from "@testing-library/react";
import { Reliability } from "./Calibration";
import { Badge } from "./ui";
import type { CalibrationScore } from "./api";

const score: CalibrationScore = {
  n: 40, brier: 0.15, brier_ci_lo: 0.09, brier_ci_hi: 0.22, reliability: 0, resolution: 0.09, uncertainty: 0.24,
  base_rate: 0.6, mean_confidence: 0.6,
  curve: [
    { lo: 0.2, hi: 0.4, n: 20, mean_confidence: 0.3, observed_rate: 0.3, ci_lo: 0.15, ci_hi: 0.52 },
    { lo: 0.8, hi: 1, n: 20, mean_confidence: 0.9, observed_rate: 0.9, ci_lo: 0.7, ci_hi: 0.97 },
    { lo: 0.4, hi: 0.6, n: 0, mean_confidence: 0, observed_rate: 0, ci_lo: 0, ci_hi: 0 },
  ],
};

describe("Badge", () => {
  it("never relies on color alone: icon plus text label", () => {
    render(<Badge tone="bad" />);
    const b = screen.getByText("Act");
    expect(b.className).toContain("tone-bad");
    expect(within(b).getByText("✕").getAttribute("aria-hidden")).toBe("true");
  });
});

describe("Reliability", () => {
  it("plots only bins with outcomes and describes them in its label", () => {
    const { container } = render(<Reliability score={score} label="offline alpha" />);
    expect(container.querySelectorAll("circle")).toHaveLength(2);
    const svg = container.querySelector("svg")!;
    expect(svg.getAttribute("aria-label")).toContain("stated 30% observed 30% (n=20)");
    expect(svg.getAttribute("aria-label")).toContain("Brier 0.150");
  });
});
