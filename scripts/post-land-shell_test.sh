#!/usr/bin/env bash
# Tests for scripts/post-land-shell.sh: the post-land check runs the shell
# tier only when main changed a shell-test input inside the window (gt-8p8h7).
# Each case builds a throwaway repo. The shell tier runs as `go run
# ./cmd/tier-sweep shell`, so a fake go on PATH records that it ran with the
# tier's name and never builds anything.
set -uo pipefail

SRC="$(cd "$(dirname "$0")" && pwd)/post-land-shell.sh"
FAILS=0
pass() { echo "PASS: $1"; }
fail() { echo "FAIL: $1"; FAILS=$((FAILS + 1)); }

FAKE_BIN=$(mktemp -d "${TMPDIR:-/tmp}/post-land-shell-bin.XXXXXX")
trap 'rm -rf "$FAKE_BIN"' EXIT
printf '#!/usr/bin/env bash\necho TIER-RAN "${@: -1}"\n' > "$FAKE_BIN/go"
chmod +x "$FAKE_BIN/go"
export PATH="$FAKE_BIN:$PATH"

# The CI runner exports GITHUB_ACTIONS, which makes the script always run the
# tier (gt-phsp89), so the skip cases below run in daemon command mode.
unset GITHUB_ACTIONS

# new_repo prints a repo with the script under test and one base commit dated
# well outside any window.
new_repo() {
  local r
  r=$(mktemp -d "${TMPDIR:-/tmp}/post-land-shell.XXXXXX")
  git -C "$r" init -q -b main
  git -C "$r" config user.email t@example.com
  git -C "$r" config user.name t
  git -C "$r" config core.hooksPath /dev/null
  mkdir -p "$r/scripts" "$r/docs"
  cp "$SRC" "$r/scripts/post-land-shell.sh"
  echo base > "$r/docs/x.md"
  git -C "$r" add -A
  GIT_COMMITTER_DATE="2020-01-01T00:00:00Z" GIT_AUTHOR_DATE="2020-01-01T00:00:00Z" \
    git -C "$r" commit -q -m base
  echo "$r"
}

# commit_at writes path in repo and commits it at date ("" = now).
commit_at() {
  local r=$1 path=$2 date=$3
  mkdir -p "$r/$(dirname "$path")"
  echo "$RANDOM" >> "$r/$path"
  git -C "$r" add -A
  if [ -n "$date" ]; then
    GIT_COMMITTER_DATE="$date" GIT_AUTHOR_DATE="$date" git -C "$r" commit -q -m "change $path"
  else
    git -C "$r" commit -q -m "change $path"
  fi
}

# --- A landing that moves no input skips the tier ---
R=$(new_repo)
commit_at "$R" docs/x.md ""
out=$(bash "$R/scripts/post-land-shell.sh" 2>&1); rc=$?
if [ "$rc" = 0 ] && ! grep -q TIER-RAN <<<"$out" && grep -q "shell tier skipped" <<<"$out"; then
  pass "docs-only change: skipped"
else
  fail "docs-only change: rc=$rc out=$out"
fi
rm -rf "$R"

# --- A sibling directory of a trigger's is not the trigger: the prefix ends in a slash ---
R=$(new_repo)
commit_at "$R" deployx/x.sh ""
out=$(bash "$R/scripts/post-land-shell.sh" 2>&1); rc=$?
if [ "$rc" = 0 ] && ! grep -q TIER-RAN <<<"$out" && grep -q "shell tier skipped" <<<"$out"; then
  pass "a trigger's sibling directory (deployx/): skipped"
else
  fail "a trigger's sibling directory: rc=$rc out=$out"
fi
rm -rf "$R"

# --- A recent change to each kind of input runs the tier ---
# internal/cmd/scheduler_integration_test.go is Go but a shell-tier input
# (gt-tqxdd): internal/makegate (the ported cases) reads schedulerTownSlots out of it. go.mod
# and cmd/ are manifest Go triggers too, since the post-land revert blames a
# landing by the same union (gt-vt2g4).
for path in scripts/install-local_test.sh plugins/p/run.sh .githooks/pre-push Makefile go.mod internal/shelltier/run.go cmd/tier-sweep/main.go internal/tiersweep/sweep.go internal/testpolicy/docker.txt internal/cmd/scheduler_integration_test.go; do
  R=$(new_repo)
  commit_at "$R" "$path" ""
  out=$(bash "$R/scripts/post-land-shell.sh" 2>&1); rc=$?
  if [ "$rc" = 0 ] && grep -q "TIER-RAN shell" <<<"$out" && grep -q "  $path" <<<"$out"; then
    pass "input $path: tier ran and names it"
  else
    fail "input $path: rc=$rc out=$out"
  fi
  rm -rf "$R"
done

# --- A coalesced landing: the input changed one commit before the tip ---
R=$(new_repo)
commit_at "$R" scripts/a.sh ""
commit_at "$R" docs/x.md ""
out=$(bash "$R/scripts/post-land-shell.sh" 2>&1)
grep -q "TIER-RAN shell" <<<"$out" && pass "coalesced: an earlier landing's input still runs the tier" \
  || fail "coalesced: $out"
rm -rf "$R"

# --- An input changed outside the window does not run it ---
R=$(new_repo)
commit_at "$R" scripts/a.sh "2020-06-01T00:00:00Z"
commit_at "$R" docs/x.md ""
out=$(bash "$R/scripts/post-land-shell.sh" 2>&1)
! grep -q TIER-RAN <<<"$out" && pass "old input: skipped" || fail "old input: $out"
rm -rf "$R"

# --- In CI the tier always runs: a skip's exit 0 is the pushed green status ---
R=$(new_repo)
commit_at "$R" docs/x.md ""
out=$(GITHUB_ACTIONS=true bash "$R/scripts/post-land-shell.sh" 2>&1); rc=$?
calls=$(grep -c 'TIER-RAN shell' <<<"$out" || true)
if [ "$rc" = 0 ] && [ "$calls" = 1 ] && grep -q "post-land-shell: CI run, no skip" <<<"$out"; then
  pass "GITHUB_ACTIONS=true: no skip, tier runs once"
else
  fail "GITHUB_ACTIONS=true: rc=$rc calls=$calls out=$out"
fi
rm -rf "$R"

# --- Without GITHUB_ACTIONS the daemon's command mode still skips ---
R=$(new_repo)
commit_at "$R" docs/x.md ""
out=$(env -u GITHUB_ACTIONS bash "$R/scripts/post-land-shell.sh" 2>&1); rc=$?
if [ "$rc" = 0 ] && ! grep -q TIER-RAN <<<"$out" && grep -q "shell tier skipped" <<<"$out"; then
  pass "no GITHUB_ACTIONS: skipped"
else
  fail "no GITHUB_ACTIONS: rc=$rc out=$out"
fi
rm -rf "$R"

# --- GITHUB_ACTIONS=false is not a CI run: skip as before ---
R=$(new_repo)
commit_at "$R" docs/x.md ""
out=$(GITHUB_ACTIONS=false bash "$R/scripts/post-land-shell.sh" 2>&1); rc=$?
if [ "$rc" = 0 ] && ! grep -q TIER-RAN <<<"$out" && grep -q "shell tier skipped" <<<"$out"; then
  pass "GITHUB_ACTIONS=false: skipped"
else
  fail "GITHUB_ACTIONS=false: rc=$rc out=$out"
fi
rm -rf "$R"

# --- The tier's exit code is the script's ---
R=$(new_repo)
printf '#!/usr/bin/env bash\necho TIER-RAN; exit 3\n' > "$FAKE_BIN/go"
commit_at "$R" scripts/a.sh ""
bash "$R/scripts/post-land-shell.sh" >/dev/null 2>&1; rc=$?
[ "$rc" = 3 ] && pass "red tier: exit code passes through" || fail "red tier: rc=$rc, want 3"
rm -rf "$R"

rm -rf "$FAKE_BIN"
if [ "$FAILS" -gt 0 ]; then
  echo "post-land-shell tests: $FAILS failure(s)"
  exit 1
fi
echo "all post-land-shell tests passed"
