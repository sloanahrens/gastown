#!/bin/bash
# Test suite for the pre-push hook integration branch guardrails.
# Creates temporary git repos to simulate push scenarios.
#
# Usage: bash .githooks/pre-push_test.sh

set -euo pipefail

# The suite runs from inside a polecat or Refinery session as often as not,
# and the hook now refuses default-branch pushes from a polecat (gt-ibt8)
# while trusting GT_REFINERY as a Refinery signal (gt-9tf9) — so clear the
# ambient role/identity signals first and let each test state its own context
# explicitly. Without this, a suite run inside a Refinery session (which sets
# GT_REFINERY=1 at spawn, internal/refinery/manager.go) would leak that var
# into the Test 28/29/33 self-grant cases and let a spoofed push through.
unset GT_ROLE GT_POLECAT GT_POLECAT_PATH GT_REFINERY 2>/dev/null || true
unset GT_REFINERY_MERGE GT_DONE_DIRECT_MERGE 2>/dev/null || true

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
HOOK="$SCRIPT_DIR/pre-push"
PASS=0
FAIL=0
WORK_DIR=""
DEFAULT_BRANCH=""

cleanup() {
  cd /tmp  # Ensure CWD exists before removing WORK_DIR
  if [[ -n "$WORK_DIR" && -d "$WORK_DIR" ]]; then
    rm -rf "$WORK_DIR"
  fi
  WORK_DIR=""
}
trap cleanup EXIT

# setup_repos [local_subdir]
# The optional subdir places the "local" clone at a chosen relative path, so a
# test can run the hook from a polecat-shaped worktree
# (<town>/<rig>/polecats/<name>/<repo>) without any env vars set.
setup_repos() {
  local local_rel="${1:-local}"
  WORK_DIR=$(mktemp -d)
  # Create a bare "remote" repo
  git init --bare "$WORK_DIR/remote.git" >/dev/null 2>&1
  # Clone it as the "local" repo
  mkdir -p "$(dirname "$WORK_DIR/$local_rel")"
  git clone "$WORK_DIR/remote.git" "$WORK_DIR/$local_rel" >/dev/null 2>&1
  cd "$WORK_DIR/$local_rel"
  git config user.email "test@example.com"
  git config user.name "Test"
  # Initial commit
  echo "init" > file.txt
  git add file.txt
  git commit -m "initial" >/dev/null 2>&1
  # Detect the default branch name (main or master)
  DEFAULT_BRANCH=$(git branch --show-current)
  git push origin "$DEFAULT_BRANCH" >/dev/null 2>&1
  # Set up origin/HEAD so hook can detect default branch
  git remote set-head origin "$DEFAULT_BRANCH" >/dev/null 2>&1
  # Copy the hook
  cp "$HOOK" "$WORK_DIR/$local_rel/.git/hooks/pre-push"
  chmod +x "$WORK_DIR/$local_rel/.git/hooks/pre-push"
}

run_hook() {
  # Simulate pre-push stdin: local_ref local_sha remote_ref remote_sha
  local local_ref=$1 local_sha=$2 remote_ref=$3 remote_sha=$4
  echo "$local_ref $local_sha $remote_ref $remote_sha" | bash "$HOOK" "origin" 2>&1
}

run_hook_env() {
  # run_hook with extra environment: run_hook_env "VAR=value VAR2=value" <refs...>
  local envs=$1
  shift
  # shellcheck disable=SC2086
  local local_ref=$1 local_sha=$2 remote_ref=$3 remote_sha=$4
  # shellcheck disable=SC2086
  echo "$local_ref $local_sha $remote_ref $remote_sha" | env $envs bash "$HOOK" "origin" 2>&1
}

# assert_live_block runs a REAL `git push` (not a hand-fed stdin) and fails if
# it was NOT refused. Running the push for real is what makes the polecat
# refusal below a live proof rather than a matcher unit test (gt-ibt8).
assert_live_block() {
  # assert_live_block <name> <envs> <refspec>
  local test_name=$1 envs=$2 refspec=$3 out="" status=0
  # shellcheck disable=SC2086
  out=$(env $envs git push origin "$refspec" 2>&1) || status=$?
  if [[ $status -eq 0 ]]; then
    echo "  FAIL: $test_name (expected live push to be refused, but it succeeded)"
    FAIL=$((FAIL + 1))
  else
    echo "  PASS: $test_name"
    printf '%s\n' "$out" | sed 's/^/        | /'
    PASS=$((PASS + 1))
  fi
}

assert_live_pass() {
  # assert_live_pass <name> <envs> <refspec> [extra push args...]
  local test_name=$1 envs=$2 refspec=$3
  shift 3
  local out="" status=0
  # shellcheck disable=SC2086
  out=$(env $envs git push origin "$refspec" "$@" 2>&1) || status=$?
  if [[ $status -eq 0 ]]; then
    echo "  PASS: $test_name"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $test_name (expected live push to succeed, but it was refused)"
    printf '%s\n' "$out" | sed 's/^/        | /'
    FAIL=$((FAIL + 1))
  fi
}

get_sha() {
  git rev-parse "$1"
}

assert_pass() {
  local test_name=$1
  shift
  if "$@" >/dev/null 2>&1; then
    echo "  PASS: $test_name"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $test_name (expected pass, got block)"
    FAIL=$((FAIL + 1))
  fi
}

assert_block() {
  local test_name=$1
  shift
  if "$@" >/dev/null 2>&1; then
    echo "  FAIL: $test_name (expected block, got pass)"
    FAIL=$((FAIL + 1))
  else
    echo "  PASS: $test_name"
    PASS=$((PASS + 1))
  fi
}

echo "=== Pre-push hook test suite ==="
echo ""
echo "=== Results: $PASS passed, $FAIL failed ==="
if [[ $FAIL -gt 0 ]]; then
  exit 1
fi
