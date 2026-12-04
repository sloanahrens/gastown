> Status: historical (2026-11), partly built. Merged in: gt-1m0kb (the beads filed from it carry the remaining work). The shape that is live is in [the architecture page](../architecture.md) (`bead_access`); the call census is `docs/design/polecat-no-bead-access-census.md`. Code and tests cite its task numbers (T2, O4, F7). Not maintained; state checked on origin/main 2026-12-02 by the presence of code only.

# Polecats with no bead access: plan

Goal: a sandbox seat holds no route to the data plane (Dolt, port 3307) and runs no `bd` or `gt` call that reads or writes a bead. The task arrives as a file at spawn, the result leaves as an outbox the host validates and applies. Tmux seats stay as they are. The operator's ruling of 2026-11-14: a polecat calls no outside service it does not need, and a polecat calling its own review is debt to purge.

## Rules the work kept

Approach A: `TASK.md` in, outbox out, sandbox seats only. One bead per task, under the split trigger. Pure Go with table tests and injected seams; no new shell or Python logic and no new `GT_` environment reads. The host validates the outbox as untrusted input and writes under the seat's actor name.

## Tasks and where they stand

| Phase | Tasks | State |
|---|---|---|
| 0 Remove what the seat calls and should not | the four local-review-round beads, the step-wisp removal chain | the `gt review-preview` command is gone from `internal/cmd`; the step-wisp chain was not re-checked |
| 1 The task file | T1 assembler, T2 parity with `gt prime`, T3 written at spawn, T4 depth-one snapshot, T5 rework facts | `internal/taskfile` exists, with `internal/cmd/taskfile_prime_parity_test.go` (T2) |
| 2 The outbox | O1 schema and validator, O2 host apply, O3 copy-out at seat end, O4 HELP request, O5 landing block | `internal/outbox`, `internal/seatship/outbox.go` and the daemon's `outbox_poll.go` (O4) exist |
| 3 File-mode client | F1 profile key, F2 prime and hook, F3 bead note and update, F4 escalate, F5 done, F6 hooks, F7 formula text | F1 exists (`bead_access: files|dolt`, default `files` since gt-dy02ob, `internal/config/types.go`); F3's write-through is in `internal/cmd/bead.go`; F2, F4 to F7 were not verified |
| 4 Proof, flip, cleanup | P1 live proof on one seat, P2 flip the default and delete the `dolt:` policy block and the 3307 Service, P3 delete the Dolt path from `gt prime` and `gt done` in sandbox mode | partly done: the default is `files` since gt-dy02ob, and `deploy/k8s/policy/kind.yaml` still has its `dolt:` block |

## Open points the first beads had to settle

- Submit-gate reads an outbox cannot answer (rejection-unchanged, acceptance checks inside `gt done`): T5 puts the rejection fact in `TASK.md` at spawn, and the acceptance check runs from the seat's file copy. A bead edited mid-run is not seen by the seat until it ends; the host's apply re-reads at seat end.
- Inbound mail and the `gt tap guard` family: guards stay in the seat (they make no bead call); inbound mail is dropped for sandbox seats.
- Whether file mode needs allow rules for the task and outbox directories in front of `bd` and `gt` in the sandbox.

Success is the P1 proof plus the P2 policy diff: a sandbox that holds routes to the model endpoint and Forgejo and none to the data plane.
