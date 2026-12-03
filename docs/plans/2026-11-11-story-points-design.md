> Status: historical (2026-11). Shipped under gt-5d9k2f. The current behaviour is in [Story points](../reference.md#story-points); this page keeps what was decided and why. Not maintained.

# Story points: what was decided

A story point is a number on a bead, written before dispatch, that says how long its polecat should take, and measured again after the bead lands. It lets the overseer and the birds see which beads are big, lets a too-big bead be split before a polecat spends an hour on it, and lets the town measure its own estimates.

## Decisions (the operator, 2026-11-11)

1. A point is polecat minutes rounded to the nearest Fibonacci number, with the arithmetic midpoints as edges (`internal/storypoints/points.go`).
2. The actual is the landing record's `polecat_secs`; `sp-actual:N` is written by the landing worker.
3. The estimate is an average, on the log scale, of three inputs that exist: a shape model on twelve features of the bead's text, a ridge regression on the embedding of its Constraints and Acceptance text, and Jev's `fits_twenty_minutes` answer. The inputs used are named by the `sp-rung:` label. With none reachable the shape model alone is used.
4. The weights are a checked-in JSON file (`internal/storypoints/weights.json`), retrained by `gt metrics storypoints-train` and changed only by a commit.
5. Shadow mode first; the split route turns on only at the operator's word. It is a trigger in minutes, not points, because no estimate reaches 21 points.
6. A bead flagged for splitting gets the split label and is not slung; the route never splits a bead itself.

## Evidence behind them

Measured on beads landed 2026-09-30 to 2026-11-11 and not re-run since; the live error figures are in the reference page.

- Median polecat time was about 7 minutes on the Haiku seat and 9 on the DeepSeek seat; the top 5% took over 40 minutes. A bead needing two om rounds took about three times as long as one that landed first time.
- Rank correlation with actual minutes on the 2026-11-03 to 11-06 holdout (371 beads): hm nearest-bead analogy 0.27 to 0.29 (fails the 0.4 bar and only names neighbours in the note), embedding ridge 0.57, Jev 0.57, shape model 0.49, shape plus Jev 0.64, all three 0.67. The gains between blends sit inside the bootstrap interval.
- Regression pulls estimates to the middle: the largest blended estimate on the holdout was 20 to 23 minutes, so "over 21 points" cannot fire. Flagging at 15 estimated minutes caught about one long bead in five, and four in ten flagged beads ran long.
- Exact-bucket accuracy is only 0.3 to 0.4; a point is a good ordering of beads, not a good prediction of minutes.

## What changed after this design

- The estimate also writes `sp-minutes:<n>`, and `sp-large` flags a predicted landing over 300 added lines.
- The retrain is weekly (the design said monthly) and can adopt by itself (`auto_adopt`); `gt metrics storypoints-eval` measures the error.
- `lint_over_minutes` makes `gt spec lint` refuse a bead whose estimate is at or over the trigger.
- The pod reaches the host's Ollama through `STORYPOINTS_EMBED_URL` (`docs/daemon-container.md`).

## Files kept here

`2026-11-11-story-points-initial-weights.json` and `2026-11-11-story-points-shape-fixtures.json` are test data: `internal/storypoints/model_test.go` and `shape_test.go` read them, and `model.go` cites the first. They stay in place. The task plan (SP1 to SP16) and the retrospective that fed this page were removed once the code and the reference page replaced them.
