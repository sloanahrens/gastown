# Deep-review plan parity fixture

`parity_test.go` holds the Go plan against the recorded shell plan on this
fixture. The shell script is deleted; do not edit `expected.txt` or
`landings.jsonl`: they are the shell's output, recorded once and compared as
written.

The fixture covers what the port must not get wrong:

- `notes.txt` lists three cursor lines out of order, so the newest one wins by
  instant rather than position: `2026-10-10T02:30:00+01:00` is `01:30Z`.
- `ledger.jsonl` holds landings out of order, a landing at the cursor instant
  (excluded; the window is strictly after it), a landing with no risk paths, an
  offset timestamp, fraction timestamps, and a torn last line (skipped and
  counted, not a refusal).
- `landings.jsonl` is the shell's slice of that ledger, oldest first, and
  `expected.txt` is the shell's stdout: the slice size, the cursor, the window
  start, the record count and the skipped count.

The script is deleted, so this recording cannot be regenerated. It stays as
written: `expected.txt` is the run's stdout, including its `out=` line.
