#!/usr/bin/env bash
# Print the release notes for a tag: the body of CHANGELOG.md's
# "## v<version>" section (up to the next "## " heading), without the
# heading itself and without leading or trailing blank lines.
#
#   scripts/release-notes.sh v0.1.0 > notes.md
#
# Fails when the section is missing or empty. release.yml's `release` job
# uses it as the draft release's body.
#
# SW_RELEASE_ROOT points it at another tree (used by the tests).
set -euo pipefail

tag="${1:?usage: release-notes.sh <tag>}"
root="${SW_RELEASE_ROOT:-$(cd "$(dirname "$0")/.." && pwd)}"
if ! [[ "$tag" =~ ^v([0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?)$ ]]; then
  echo "::error::tag '$tag' is not a release tag like v0.1.0" >&2
  exit 1
fi

notes=$(awk -v h="## $tag" '
  index($0, "## ") == 1 {
    if (on) exit
    if ($0 == h || index($0, h " ") == 1) { on = 1; next }
  }
  on { print }
' "$root/CHANGELOG.md" | sed -e '/./,$!d')
# ($(...) has already dropped the trailing blank lines.)

if [ -z "${notes//[[:space:]]/}" ]; then
  echo "::error::CHANGELOG.md has no notes under '## $tag'" >&2
  exit 1
fi
printf '%s\n' "$notes"
