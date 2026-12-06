## Changelog

- 2026-11-30 gt-vg9sl3: dropped the Host Hygiene section; the Host Hygiene rule moved to ~/.claude/docs/bird-handbook.md (How you work); sandbox seats do not need it.
- 2026-11-20 gt-d0rks4: the lint box is ticked after `go vet` and the Gate's test commands; the `gt done` and red-gate bullets merged into that rule.
- 2026-11-01 gt-wguxe: a failing test outside the diff is reported with `gt done --finding`; the town files the Found bead and the polecat files nothing.
- 2026-10-27 gt-3vgbi: moved the shared host-hygiene rules and the testing norms into the repo from ~/gt/gastown/directives/_common.md; the testing norms are the byte-identical 21-line text (md5 fc0141bd7290b193679763095c7a00dc) that five rigs carry, so "golden files for prompts" is now in the gastown norms too.
- 2026-10-31 gt-pccx7: dropped the host-hygiene incident story, the CGO/ICU flags and the Test-load section (a polecat runs no full suite; the Makefile exports the flags).
- 2026-10-27 gt-3vgbi: the introducing bead of each rule is not recorded in its source file; the rules are cited here by the bead that moved them.

# Testing norms (rig directive)

Applies to every agent working this rig, whatever formula is running.

- Changed behavior ships with tests at the repo's established seams: table-driven
  units, golden files for prompts, stub-backend e2e. No model calls in tests, ever.
- A bug fix includes a test that fails before the fix and passes after.
- Every new Test function and t.Run body calls t.Parallel() first, and no test
  uses t.Setenv: the gate's internal/testpolicy refuses both, and a seat cannot
  run that check.
- While you work, run only the test or file covering your change; never rerun a
  command without an edit in between.
- Run `gt done` last: runs presubmit (`docs/testing.md`), lint included;
  fix what it names, rerun. Never run `make test`, `make lint` or
  `make gate`: the landing runs the full gate; om weighs tests by `.om.json`.
  Tick a lint passes box once `go vet` and the Gate pass; untick it if the
  landing's lint fails. Never leave it unticked.
- A failing test your diff does not touch has a cause. Do not file a bead: run
  `gt done --status DEFERRED --finding "<test name, full output, how you ran it>"`
  and the town files the Found bead. Do not retry it or add sleeps or longer
  timeouts to make it pass.
- A fix to a `tap_guard_*.go` file starts with a corpus row in `internal/cmd/testdata/guard_corpus.tsv` (command, context, verdict, bead id, stamp) that documents the case and carries the new stamp; `TestGuardChangeAddsCorpusRow` names the stamp to add.
