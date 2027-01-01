#!/usr/bin/env bash
# Tests scripts/tap-push.sh against local bare repos standing in for the tap:
# two jobs push to it concurrently (swarmwatch's formula bump here and the
# ligus repo's own bump of its formula), the loser's first push is rejected,
# its retry succeeds, and nothing is committed twice. Then tests
# scripts/gen-formula.sh offline: the formula it writes for a fixture
# SHA256SUMS, and its refusals. (Ported from langstroth-ai/ligus-term.)
#
#   bash scripts/test-tap-push.sh
# check() evals its condition later, so the single quotes (and variables only
# read inside them) are deliberate.
# shellcheck disable=SC2016,SC2034
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
push="$here/tap-push.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# Ignore the caller's git config (signing, hooks, default branch).
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export TAP_PUSH_BACKOFF=0
fails=0

ok() { echo "ok   - $*"; }
fail() { echo "FAIL - $*"; fails=$((fails + 1)); }
check() { if eval "$2"; then ok "$1"; else fail "$1"; fi; }

# The apply commands: swarmwatch's formula job (set_sw) and, standing in for the
# ligus repo's release writing the same tap, its formula (set_ligus).
set_sw() { mkdir -p Formula && printf 'class Swarmwatch < Formula\n  version "%s"\nend\n' "$1" > Formula/swarmwatch.rb; }
set_ligus() { mkdir -p Formula && printf 'class Ligus < Formula\n  # %s\nend\n' "$1" > Formula/ligus.rb; }
export -f set_sw set_ligus

# A fresh bare "tap" with one seed commit; prints its path.
new_tap() {
  local tap="$work/$1.git" seed="$work/$1-seed"
  git init -q --bare -b main "$tap"
  git init -q -b main "$seed"
  (cd "$seed" && set_sw 0.0.9 && set_ligus 0.0.9 &&
    git add -A && git -c user.name=seed -c user.email=seed@example.com commit -q -m seed &&
    git remote add origin "$tap" && git push -q origin main)
  echo "$tap"
}
count() { git --git-dir="$1" rev-list --count main; }
subjects() { git --git-dir="$1" log --format=%s main; }

# 1. Concurrent swarmwatch and ligus bumps: both clone the same tip, the ligus
# job pushes first, so the swarmwatch job's first push is rejected and retried.
tap=$(new_tap race)
git clone -q "$tap" "$work/sw"
git clone -q "$tap" "$work/ligus"
"$push" "$work/ligus" "ligus 0.1.0" set_ligus 0.1.0 > "$work/ligus.log" 2>&1
if "$push" "$work/sw" "swarmwatch 0.1.0" set_sw 0.1.0 > "$work/sw.log" 2>&1; then
  ok "the rejected push succeeds on retry"
else
  fail "the rejected push succeeds on retry"; cat "$work/sw.log"
fi
check "the first swarmwatch push was rejected" 'grep -q "rejected (attempt 1)" "$work/sw.log"'
check "the retry pushed on attempt 2" 'grep -q "attempt 2)" "$work/sw.log"'
check "exactly one commit per bump" '[ "$(count "$tap")" -eq 3 ]'
subjects_log=$(subjects "$tap")
check "each bump committed once" '[ "$(sort <<<"$subjects_log" | uniq -d)" = "" ] && grep -qx "ligus 0.1.0" <<<"$subjects_log" && grep -qx "swarmwatch 0.1.0" <<<"$subjects_log"'
check "both changes are on the tap" '[[ "$(git --git-dir="$tap" show main:Formula/swarmwatch.rb)" == *\"0.1.0\"* && "$(git --git-dir="$tap" show main:Formula/ligus.rb)" == *0.1.0* ]]'
check "commits use the bot identity" '[ "$(git --git-dir="$tap" log -1 --format=%an main)" = "github-actions[bot]" ]'

# 2. Rerunning a bump the tap already has commits nothing.
git clone -q "$tap" "$work/rerun"
"$push" "$work/rerun" "swarmwatch 0.1.0" set_sw 0.1.0 > "$work/rerun.log" 2>&1
check "a rerun makes no commit" '[ "$(count "$tap")" -eq 3 ] && grep -q "nothing to push" "$work/rerun.log"'

# 3. Two jobs racing with the SAME change (a rerun beside the original): the
# loser's commit is dropped by the rebase, so there is no duplicate.
tap=$(new_tap same)
git clone -q "$tap" "$work/a"
git clone -q "$tap" "$work/b"
# A different commit date than b's, so the two commits differ even when both
# land in the same second (identical commits would trivially dedupe).
GIT_AUTHOR_DATE="2001-01-01T00:00:00Z" GIT_COMMITTER_DATE="2001-01-01T00:00:00Z" \
  "$push" "$work/a" "swarmwatch 0.2.0" set_sw 0.2.0 > /dev/null 2>&1
"$push" "$work/b" "swarmwatch 0.2.0" set_sw 0.2.0 > "$work/b.log" 2>&1
check "the same change racing lands once" '[ "$(count "$tap")" -eq 2 ] && grep -q "nothing to push" "$work/b.log"'

# 4. A conflicting change on the tap (someone else edited the same file):
# the retry starts from the tap's tip and re-applies the bump.
tap=$(new_tap conflict)
git clone -q "$tap" "$work/c1"
git clone -q "$tap" "$work/c2"
"$push" "$work/c1" "swarmwatch 0.3.0" set_sw 0.3.0 > /dev/null 2>&1
"$push" "$work/c2" "swarmwatch 0.3.1" set_sw 0.3.1 > "$work/c2.log" 2>&1
check "a conflicting push is re-applied on the tap's tip" '[ "$(count "$tap")" -eq 3 ] && [[ "$(git --git-dir="$tap" show main:Formula/swarmwatch.rb)" == *\"0.3.1\"* ]]'

# 5. A truly concurrent pair of pushes, many times: both always land.
tap=$(new_tap parallel)
for i in 1 2 3 4 5; do
  rm -rf "$work/p1" "$work/p2"
  git clone -q "$tap" "$work/p1"
  git clone -q "$tap" "$work/p2"
  "$push" "$work/p1" "ligus 1.$i.0" set_ligus "1.$i.0" > "$work/p1.log" 2>&1 &
  p1=$!
  "$push" "$work/p2" "swarmwatch 1.$i.0" set_sw "1.$i.0" > "$work/p2.log" 2>&1 &
  p2=$!
  r1=0 r2=0
  wait "$p1" || r1=$?
  wait "$p2" || r2=$?
  if [ "$r1" -ne 0 ] || [ "$r2" -ne 0 ]; then cat "$work/p1.log" "$work/p2.log"; fail "parallel round $i"; fi
done
check "every parallel bump landed exactly once" '[ "$(count "$tap")" -eq 11 ] && [ "$(subjects "$tap" | sort | uniq -d)" = "" ]'

# 6. A tap that keeps rejecting gives up after the attempt limit and fails.
tap=$(new_tap reject)
printf '#!/bin/sh\necho "rejected by hook" >&2\nexit 1\n' > "$tap/hooks/pre-receive"
chmod +x "$tap/hooks/pre-receive"
git clone -q "$tap" "$work/r"
if "$push" "$work/r" "swarmwatch 0.4.0" set_sw 0.4.0 > "$work/r.log" 2>&1; then
  fail "gives up after 5 attempts"
else
  check "gives up after 5 attempts" '[ "$(grep -c "rejected (attempt" "$work/r.log")" -eq 4 ] && grep -q "after 5 attempts" "$work/r.log" && [ "$(count "$tap")" -eq 1 ]'
fi

# 7. A failing apply command fails the push without committing.
tap=$(new_tap applyfail)
git clone -q "$tap" "$work/f"
if "$push" "$work/f" "x" false > /dev/null 2>&1; then fail "a failed apply fails"; else ok "a failed apply fails"; fi
check "a failed apply commits nothing" '[ "$(count "$tap")" -eq 1 ]'

# 8. gen-formula.sh writes the formula from a release's SHA256SUMS.
gen="$here/gen-formula.sh"
sums="$work/SHA256SUMS"
: > "$sums"
for t in darwin_arm64 darwin_amd64 linux_amd64 linux_arm64; do
  printf '%s  swarmwatch_0.1.0_%s.tar.gz\n' "$(printf '%s' "$t" | shasum -a 256 | cut -d' ' -f1)" "$t" >> "$sums"
done
if "$gen" v0.1.0 "$sums" > "$work/swarmwatch.rb" 2> "$work/gen.log"; then
  ok "gen-formula writes a formula"
else
  fail "gen-formula writes a formula"; cat "$work/gen.log"
fi
f="$work/swarmwatch.rb"
check "the formula starts flush with the class" '[ "$(head -1 "$f")" = "class Swarmwatch < Formula" ]'
check "the formula has the version" 'grep -qx "  version \"0.1.0\"" "$f"'
for t in darwin_arm64 darwin_amd64 linux_amd64 linux_arm64; do
  h=$(printf '%s' "$t" | shasum -a 256 | cut -d' ' -f1)
  url="https://github.com/langstroth-ai/swarmwatch/releases/download/v0.1.0/swarmwatch_0.1.0_${t}.tar.gz"
  # The url line is followed by its own target's sha256.
  check "the formula pins $t" 'grep -A1 -F "url \"$url\"" "$f" | grep -qF "sha256 \"$h\""'
done
check "the formula installs the binary and tests its version" 'grep -qF "bin.install \"swarmwatch\"" "$f" && grep -qF "shell_output(\"#{bin}/swarmwatch version\")" "$f"'
check "the formula is Apache-2.0" 'grep -qF "license \"Apache-2.0\"" "$f"'
check "the formula has every platform block" '(for b in on_macos on_linux on_arm on_intel; do grep -q "$b do" "$f" || exit 1; done)'
if command -v ruby > /dev/null; then
  check "the formula is valid Ruby" 'ruby -c "$f" > /dev/null'
fi
grep -v linux_arm64 "$sums" > "$work/short"
if "$gen" v0.1.0 "$work/short" > /dev/null 2> "$work/gen.log"; then
  fail "a SHA256SUMS without a target is refused"
else
  check "a SHA256SUMS without a target is refused" 'grep -q "no sha256 for swarmwatch_0.1.0_linux_arm64.tar.gz" "$work/gen.log"'
fi
if "$gen" 0.1.0 "$sums" > /dev/null 2>&1; then fail "a tag without v is refused"; else ok "a tag without v is refused"; fi
if "$gen" v0.1.1 "$sums" > /dev/null 2>&1; then fail "another version's sums are refused"; else ok "another version's sums are refused"; fi
if "$gen" v0.1.0 "$sums" 'evil/repo"; system("x")' > /dev/null 2>&1; then fail "a bad repo is refused"; else ok "a bad repo is refused"; fi

if [ "$fails" -ne 0 ]; then
  echo "$fails failed"
  exit 1
fi
echo "all tap-push and formula tests passed"
