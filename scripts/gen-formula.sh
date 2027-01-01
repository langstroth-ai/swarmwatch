#!/usr/bin/env bash
# Write the Homebrew formula (Formula/swarmwatch.rb on the
# langstroth-ai/homebrew-ligus tap) for a published release to stdout.
#
#   scripts/gen-formula.sh <tag> <SHA256SUMS> [owner/repo] > swarmwatch.rb
#
# The archives' hashes come from the release's own SHA256SUMS (the file
# check-release-assets.py verified against GitHub's digests before publish).
# Fails if any target's archive is missing from it. release.yml's formula job
# runs it after publish, then scripts/tap-push.sh pushes the file;
# scripts/test-tap-push.sh tests it offline.
set -euo pipefail

tag="${1:?usage: gen-formula.sh <tag> <SHA256SUMS> [owner/repo]}"
sums="${2:?usage: gen-formula.sh <tag> <SHA256SUMS> [owner/repo]}"
repo="${3:-langstroth-ai/swarmwatch}"

if ! [[ "$tag" =~ ^v([0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?)$ ]]; then
  echo "gen-formula: '$tag' is not a release tag like v0.1.0" >&2
  exit 2
fi
version="${BASH_REMATCH[1]}"
if ! [[ "$repo" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]]; then
  echo "gen-formula: '$repo' is not owner/repo" >&2
  exit 2
fi
base="https://github.com/$repo/releases/download/$tag"

# The hash of one target's archive, from SHA256SUMS ("<hash>  <name>").
sha() {
  local name="swarmwatch_${version}_$1.tar.gz" h
  h=$(awk -v n="$name" '{f = $2; sub(/^\*/, "", f)} f == n {print $1; exit}' "$sums")
  if ! [[ "$h" =~ ^[0-9a-f]{64}$ ]]; then
    echo "gen-formula: $sums has no sha256 for $name" >&2
    return 1
  fi
  printf '%s' "$h"
}

# Must match check-release-assets.py's TARGETS (test-release-workflow.rb).
darwin_arm64=$(sha darwin_arm64)
darwin_amd64=$(sha darwin_amd64)
linux_arm64=$(sha linux_arm64)
linux_amd64=$(sha linux_amd64)

cat <<RUBY
class Swarmwatch < Formula
  desc "Observability for agent swarms: run trees, one cost ledger, turns on hardware"
  homepage "https://github.com/${repo}"
  version "${version}"
  license "Apache-2.0"

  on_macos do
    on_arm do
      url "${base}/swarmwatch_${version}_darwin_arm64.tar.gz"
      sha256 "${darwin_arm64}"
    end
    on_intel do
      url "${base}/swarmwatch_${version}_darwin_amd64.tar.gz"
      sha256 "${darwin_amd64}"
    end
  end

  on_linux do
    on_arm do
      url "${base}/swarmwatch_${version}_linux_arm64.tar.gz"
      sha256 "${linux_arm64}"
    end
    on_intel do
      url "${base}/swarmwatch_${version}_linux_amd64.tar.gz"
      sha256 "${linux_amd64}"
    end
  end

  def install
    bin.install "swarmwatch"
  end

  def caveats
    <<~EOS
      Start it with: swarmwatch serve
      The UI is on http://127.0.0.1:7317; OTLP on 127.0.0.1:4317 (gRPC) and :4318 (HTTP).
    EOS
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/swarmwatch version")
  end
end
RUBY
