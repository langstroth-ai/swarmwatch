import { useEffect, useRef } from "react";
import { Account } from "./Account";
import { Agents } from "./Agents";
import { Alerts } from "./Alerts";
import { Calibration } from "./Calibration";
import { Cost } from "./Cost";
import { Health, Hosts } from "./Health";
import { Inspection } from "./Inspection";
import { RunDetail } from "./RunDetail";
import { RunList } from "./RunList";
import { useHash, useTimeRange } from "./hooks";
import { route, withParams } from "./route";
import { startClock } from "./clock";
import { ConnectMenu, HelpMenu, LiveChip, RangePicker, ThemeButton } from "./Shell";

interface Section {
  label: string;
  /** pages are the route heads this section owns; the first is its landing page. */
  pages: string[];
  /** sub lists the section's pages when it has more than one. */
  sub?: { label: string; page: string }[];
}

// Seven sections grouped by the question they answer: is it OK now (Home),
// what happened (Runs, Agents), what it costs, the machines and endpoints
// underneath, how the agents behave, and what is firing.
export const sections: Section[] = [
  { label: "Home", pages: [""] },
  { label: "Runs", pages: ["runs"] },
  { label: "Agents", pages: ["agents"] },
  { label: "Cost", pages: ["cost"] },
  {
    label: "Infrastructure",
    pages: ["health", "hosts"],
    sub: [
      { label: "Inference endpoints", page: "health" },
      { label: "Hosts", page: "hosts" },
    ],
  },
  { label: "Behaviour", pages: ["calibration"] },
  { label: "Alerts", pages: ["alerts"] },
];

// Pages whose data follows the global time range; the picker shows only there.
const rangedPages = new Set(["", "agents", "cost", "health", "calibration"]);

// Section names that also work as routes.
const pageAlias: Record<string, string> = { infrastructure: "health", behaviour: "calibration" };

function View({ page, parts }: { page: string; parts: string[] }) {
  switch (page) {
    case "":
      return <Inspection />;
    case "runs":
      return parts[1] ? <RunDetail id={parts[1]} sel={parts[2] ?? ""} /> : <RunList />;
    case "agents":
      return <Agents />;
    case "cost":
      return <Cost />;
    case "health":
      return <Health />;
    case "hosts":
      return <Hosts />;
    case "alerts":
      return <Alerts />;
    case "calibration":
      return <Calibration />;
  }
  return (
    <p>
      No such page. <a href="#/">Back to the overview</a>.
    </p>
  );
}

export function App() {
  const hash = useHash();
  const [range] = useTimeRange();
  const parts = route(hash);
  const page = pageAlias[parts[0] ?? ""] ?? parts[0] ?? "";
  const key = `${page}/${parts[1] ?? ""}`;
  const section = sections.find((s) => s.pages.includes(page));
  const mainRef = useRef<HTMLElement>(null);
  const first = useRef(true);
  useEffect(() => startClock(), []);
  // Move focus to the new page on navigation (not on first load) so
  // keyboard and screen-reader users land on the content.
  useEffect(() => {
    if (first.current) {
      first.current = false;
      return;
    }
    mainRef.current?.focus();
  }, [key]);
  // Section links carry the time range so it follows the viewer around.
  const href = (p: string) => withParams(`#/${p}`, { t: range });
  return (
    <>
      <a
        className="skip"
        href="#main"
        onClick={(e) => {
          e.preventDefault();
          mainRef.current?.focus();
        }}
      >
        Skip to content
      </a>
      <header>
        <a href={href("")} className="brand">
          swarmwatch
        </a>
        <nav aria-label="Sections">
          <ul>
            {sections.map((s) => (
              <li key={s.label}>
                <a href={href(s.pages[0])} aria-current={s === section ? "page" : undefined}>
                  {s.label}
                </a>
              </li>
            ))}
          </ul>
        </nav>
        <div className="tools">
          {rangedPages.has(page) && <RangePicker />}
          <LiveChip />
          <ConnectMenu />
          <HelpMenu />
          <ThemeButton />
          <Account />
        </div>
      </header>
      <main id="main" ref={mainRef} tabIndex={-1}>
        {section?.sub && (
          <nav className="subnav" aria-label={section.label}>
            <ul>
              {section.sub.map((s) => (
                <li key={s.page}>
                  <a href={href(s.page)} aria-current={s.page === page ? "page" : undefined}>
                    {s.label}
                  </a>
                </li>
              ))}
            </ul>
          </nav>
        )}
        <View page={page} parts={parts} />
      </main>
    </>
  );
}
