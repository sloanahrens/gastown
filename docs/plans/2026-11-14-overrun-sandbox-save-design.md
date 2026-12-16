> Status: historical (2026-11). Shipped under gt-wfulze. The behaviour is summarised in the Overrun guard note of [the daemon patrols page](../guides/daemon-patrols.md), which cites this page by path; the code is `internal/daemon/overrun_guard*.go`. Not maintained.

# The overrun stop saves a sandbox seat's work from inside its sandbox

## Problem

The overrun guard stops a seat after its time limit and is meant to keep the seat's work. For a sandbox seat the work is in the sandbox's clone; the host worktree is a stub that stays at main. Two stops on 2026-11-14 looked like lost work and were not (the commit was on origin, and the guard's log named the stub's tip). The real gap was read from the code: the save step and the dirty check resolved the host stub, so uncommitted edits in the sandbox were never committed and died with it; a sandbox that was already gone read as "nothing to lose" even when origin lacked the branch; and several log lines described the stub as if it were the seat's work.

## Decision

Route the git handle, not the work. `git.Git` runs every call through an injectable exec (`git.NewGitWithExec`, `internal/git/exec.go`). For a sandbox seat the guard builds a `Git` whose exec runs `git -C <clone dir>` inside the sandbox, through the same exec the sandbox pusher uses, so the save, the dirty check, the push and the reset all take their handle from one function, `overrunSeatGit`, and run the same code for both kinds of seat. The checkpoint guards (conflict and rebase skip, revert guard, runtime-path exclusion, unstage on refusal) therefore apply to the sandbox clone unchanged.

Rejected: a shell snippet in the sandbox that adds, commits and pushes (it copies the checkpoint guards and the copies drift), and copying the clone to the host first (a new transfer path, double the storage, a slower stop).

The in-sandbox runner (`session.SandboxGitExec`) passes argv as separate elements with no shell, and refuses a call that `session.SandboxGitRefusal` rejects before anything is sent.

## The sandbox-gone rule

`ErrNothingToPush` from the sandbox handle during the save or the dirty check is never read as clean: it becomes `errSandboxGone`. When the stop finds the sandbox gone it asks origin for the seat's branch:

- Origin holds it: the stop proceeds. Nothing is raised.
- Origin answered that it does not: a WARNING names the seat, the branch and what origin holds, an attention item goes to the overseer, and the bead is handed back, because nothing can be saved.
- The read of origin itself failed: the answer is unknown, so the stop warns, raises the item, and keeps the bead; the retry is counted in the stop's persisted state and capped at `overrunSaveMaxAttempts`, after which the bead is handed back with a note and a high-severity item. Handing a bead back on an unreadable origin is the incident this design exists to prevent.

Every log line that names a tip or a worktree says which one it examined: the sandbox clone or the host stub.

## Not decided here

The host stub itself (removing it or making it track the sandbox) and the landing worker's stale-branch deletion. The question of why a seat that escalated for help and was answered by a bead comment did not resume (gastown/toast, gt-74tzuk, 2026-11-14) was given to a trace bead; no outcome is recorded in this repository.

## Testing

Unit tests through the guard's seams, with the sandbox clone a scripted fake exec; the headline test fails on the old code (a dirty clone and a clean host stub saved nothing) and rides with the fix.
