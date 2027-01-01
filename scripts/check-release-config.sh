#!/usr/bin/env bash
# Refuse to release unless the tag is v<the version the chart and image ship>
# and the changelog has a released entry for it.
#
#   scripts/check-release-config.sh v0.1.0
#
# Checks, before anything is built or uploaded:
#   - the tag is a plain release tag (v1.2.3 or v1.2.3-rc.1);
#   - deploy/helm/swarmwatch/Chart.yaml has version == appVersion == the
#     tag's version (appVersion is the image tag the chart deploys, so the
#     image, the chart and the binaries all carry one version);
#   - CHANGELOG.md has a "## v<version>" section with notes in it (the
#     release notes, scripts/release-notes.sh), and that section is not
#     marked "(unreleased)": mark it released (drop the marker, or write the
#     date: "## v0.1.0 (2026-11-21)") in the commit you cut.
#
# cut-release.yml runs it before tagging, and release.yml before building.
#
# SW_RELEASE_ROOT points it at another tree (used by the tests).
# SW_ALLOW_UNRELEASED=1 accepts an "(unreleased)" section (CI uses it to
# check the tree on main, where the next version is still unreleased).
set -euo pipefail

tag="${1:?usage: check-release-config.sh <tag>}"
root="${SW_RELEASE_ROOT:-$(cd "$(dirname "$0")/.." && pwd)}"
chart="$root/deploy/helm/swarmwatch/Chart.yaml"
changelog="$root/CHANGELOG.md"

if ! [[ "$tag" =~ ^v([0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?)$ ]]; then
  echo "::error::tag '$tag' is not a release tag like v0.1.0"
  exit 1
fi
want="${BASH_REMATCH[1]}"

# Top-level keys only (a nested `version:` would be indented).
field() { awk -F': *' -v k="$1" '$1 == k {gsub(/"|'"'"'| *#.*$/, "", $2); print $2; exit}' "$chart"; }

fail=0
if [ ! -f "$chart" ]; then
  echo "::error::$chart is missing"
  exit 1
fi
version=$(field version)
app=$(field appVersion)
if [ "$version" != "$want" ]; then
  echo "::error::Chart.yaml has version '$version', not $want (the tag $tag)"
  fail=1
fi
if [ "$app" != "$want" ]; then
  echo "::error::Chart.yaml has appVersion '$app', not $want (the tag $tag); the image is tagged $want"
  fail=1
fi

heading=""
if [ -f "$changelog" ]; then
  # The "## v<version>" line, exactly that version (v0.1.0 is not v0.1.0-rc.1).
  heading=$(grep -m1 -E "^## v${want//./\\.}( |$)" "$changelog" || true)
fi
if [ -z "$heading" ]; then
  echo "::error::CHANGELOG.md has no '## v$want' section"
  fail=1
elif [[ "$heading" == *"(unreleased)"* ]] && [ "${SW_ALLOW_UNRELEASED:-}" != 1 ]; then
  echo "::error::CHANGELOG.md still marks v$want '(unreleased)': mark it released (e.g. '## v$want ($(date -u +%Y-%m-%d))') in the commit you cut"
  fail=1
elif ! SW_RELEASE_ROOT="$root" "$(dirname "$0")/release-notes.sh" "$tag" > /dev/null; then
  fail=1
fi

[ "$fail" -eq 0 ] && echo "release config OK: $tag = Chart.yaml version = appVersion = CHANGELOG.md"
exit "$fail"
