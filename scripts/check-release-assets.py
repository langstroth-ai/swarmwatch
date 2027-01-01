#!/usr/bin/env python3
"""Check that a draft release holds every asset before it is published.

    scripts/check-release-assets.py --repo owner/repo --release-id ID --tag vX.Y.Z
    scripts/check-release-assets.py --from-dir DIR --tag vX.Y.Z

release.yml's publish job runs this on the draft after every build, the
checksums job, the image and the chart succeeded. The `needs:` graph already
guarantees the jobs passed; this checks what they left on THIS release, so a
job that "succeeded" without uploading (or uploaded elsewhere) cannot get a
release published. It fails unless:

  - every target in TARGETS has swarmwatch_<version>_<target>.tar.gz;
  - SHA256SUMS is there and has exactly one "<sha256>  <archive>" line per
    archive (and nothing else), and each hash equals the archive's digest as
    GitHub recorded it (when GitHub reports one);
  - there are no other assets (say, a stray archive of another version);
  - every asset finished uploading (state "uploaded").

--from-dir reads assets.json ([{name, state, digest}]) and SHA256SUMS from
DIR instead of the GitHub API (used by the tests).

Ported from langstroth-ai/ligus-term (itself from the ligus repo).
"""
from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
import tempfile

# GOOS_GOARCH. Must match release.yml's build matrix, ci.yml's targets matrix
# and scripts/gen-formula.sh (scripts/test-release-workflow.rb checks all).
TARGETS = (
    "darwin_arm64",
    "darwin_amd64",
    "linux_amd64",
    "linux_arm64",
)
SUMS = "SHA256SUMS"
TAG_RE = re.compile(r"^v(\d+\.\d+\.\d+(?:-[0-9A-Za-z.]+)?)$")


def archive(version: str, target: str) -> str:
    return f"swarmwatch_{version}_{target}.tar.gz"


def check(assets: list[dict], sums_text: str | None, tag: str) -> list[str]:
    m = TAG_RE.match(tag)
    if not m:
        return [f"malformed tag {tag!r}"]
    version = m.group(1)
    want = [archive(version, t) for t in TARGETS]
    by_name = {a["name"]: a for a in assets}
    errors = []
    for a in assets:
        if a.get("state", "uploaded") != "uploaded":
            errors.append(f"{a['name']}: upload not finished (state {a.get('state')!r})")
    for name in sorted(set(by_name) - set(want) - {SUMS}):
        errors.append(f"{name}: not an asset of {tag} (expected only {', '.join(want)} and {SUMS})")
    for name in want:
        if name not in by_name:
            errors.append(f"{name}: missing from the release")
    if SUMS not in by_name:
        errors.append(f"{SUMS}: missing from the release")
        return errors

    listed: dict[str, str] = {}
    for line in (sums_text or "").splitlines():
        if not line.strip():
            continue
        parts = line.split()
        if len(parts) != 2 or not re.fullmatch(r"[0-9a-f]{64}", parts[0]):
            errors.append(f"{SUMS}: not a sha256 line: {line!r}")
            continue
        name = parts[1].lstrip("*")
        if name in listed:
            errors.append(f"{SUMS}: {name} listed twice")
        listed[name] = parts[0]
    for name in sorted(set(listed) - set(want)):
        errors.append(f"{SUMS}: lists {name}, which is not an archive of {tag}")
    for name in want:
        if name not in listed:
            errors.append(f"{SUMS}: has no line for {name}")
            continue
        digest = (by_name.get(name) or {}).get("digest") or ""
        if digest.startswith("sha256:") and digest[len("sha256:"):] != listed[name]:
            errors.append(f"{name}: GitHub's digest {digest} differs from {SUMS}")
    return errors


def gh(*args: str) -> bytes:
    return subprocess.run(["gh", *args], check=True, capture_output=True).stdout


def fetch(repo: str, release_id: str, out: str) -> None:
    pages = json.loads(gh("api", "--paginate", "--slurp", f"repos/{repo}/releases/{release_id}/assets?per_page=100").decode() or "[]")
    assets = [{"id": a["id"], "name": a["name"], "state": a.get("state"), "digest": a.get("digest")}
              for page in pages for a in page]
    with open(os.path.join(out, "assets.json"), "w") as f:
        json.dump(assets, f)
    for a in assets:
        if a["name"] == SUMS:
            data = gh("api", "-H", "Accept: application/octet-stream", f"repos/{repo}/releases/assets/{a['id']}")
            with open(os.path.join(out, SUMS), "wb") as f:
                f.write(data)


def load_dir(d: str):
    with open(os.path.join(d, "assets.json")) as f:
        assets = json.load(f)
    p = os.path.join(d, SUMS)
    sums = None
    if os.path.exists(p):
        with open(p) as f:
            sums = f.read()
    return assets, sums


def main() -> int:
    ap = argparse.ArgumentParser(description="Check a draft release holds every swarmwatch asset.")
    ap.add_argument("--repo", help="owner/repo (with --release-id)")
    ap.add_argument("--release-id", help="the draft release's id")
    ap.add_argument("--from-dir", help="read assets.json and SHA256SUMS from DIR instead of GitHub")
    ap.add_argument("--tag", required=True, help="the release tag, e.g. v0.1.0")
    a = ap.parse_args()
    if a.from_dir:
        assets, sums = load_dir(a.from_dir)
    else:
        if not (a.repo and a.release_id):
            print("--repo and --release-id are required without --from-dir", file=sys.stderr)
            return 2
        with tempfile.TemporaryDirectory() as d:
            fetch(a.repo, a.release_id, d)
            assets, sums = load_dir(d)
    errors = check(assets, sums, a.tag)
    for e in errors:
        print(f"::error::release assets: {e}")
    if not errors:
        print(f"release assets OK for {a.tag}: {len(assets)} assets, swarmwatch for {', '.join(TARGETS)} and {SUMS}")
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main())
