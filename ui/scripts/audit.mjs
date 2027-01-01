// npm audit with one owner-approved exception, which expires on its own.
//
// GHSA-fc5q-39xc-vjpf (picomatch ReDoS) has no patched release yet and only
// reaches us through vite/vitest matching our own config globs at build and
// test time, not the shipped UI. Any other advisory at moderate or above fails,
// and so does this one once a picomatch newer than 4.0.7 is published, so the
// exception can't outlive the fix.
import { execFileSync } from "node:child_process";

const IGNORED = new Set(["GHSA-fc5q-39xc-vjpf"]);
const LEVELS = ["info", "low", "moderate", "high", "critical"];
const MIN = LEVELS.indexOf("moderate");

function run(args) {
  try {
    return execFileSync("npm", args, { encoding: "utf8", stdio: ["ignore", "pipe", "inherit"] });
  } catch (err) {
    // npm audit exits non-zero when it finds anything; the JSON is still on stdout.
    if (err.stdout) return err.stdout;
    throw err;
  }
}

const latest = run(["view", "picomatch", "version"]).trim();
if (latest !== "4.0.7") {
  console.error(`picomatch ${latest} is out: upgrade it and remove ${[...IGNORED].join(", ")} from scripts/audit.mjs`);
  process.exit(1);
}

const report = JSON.parse(run(["audit", "--json"]));
const failing = [];
for (const [name, v] of Object.entries(report.vulnerabilities ?? {})) {
  if (LEVELS.indexOf(v.severity) < MIN) continue;
  // `via` holds advisories (objects) or names of vulnerable dependencies (strings).
  const advisories = v.via.filter((x) => typeof x === "object");
  const own = advisories.filter((a) => !IGNORED.has(a.url?.split("/").pop()));
  const onlyThroughDeps = advisories.length === 0;
  if (own.length > 0) failing.push(`${name}: ${own.map((a) => a.url).join(", ")}`);
  else if (onlyThroughDeps && !v.via.every((dep) => dependsOnlyOnIgnored(dep, report))) failing.push(`${name} (via ${v.via.join(", ")})`);
}

function dependsOnlyOnIgnored(dep, rep, seen = new Set()) {
  if (seen.has(dep)) return true;
  seen.add(dep);
  const v = rep.vulnerabilities?.[dep];
  if (!v) return true;
  return v.via.every((x) =>
    typeof x === "object" ? IGNORED.has(x.url?.split("/").pop()) : dependsOnlyOnIgnored(x, rep, seen),
  );
}

if (failing.length > 0) {
  console.error("npm audit: advisories at moderate or above:\n  " + failing.join("\n  "));
  process.exit(1);
}
console.log(`npm audit: clean apart from ${[...IGNORED].join(", ")} (picomatch ${latest}, no fix released)`);
