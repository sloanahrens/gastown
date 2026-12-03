> Status: historical (2026-11). Merged in: gt-i1aoho; the cap it asked for shipped as gt-uya91p. Not maintained. `internal/storypoints/estimate/size.go` cites this page by path.

# The estimator floor: why small beads estimate 11 to 13 minutes

Traced 2026-11-14 against origin/main `5efde70c` with the embedded weights (`internal/storypoints/weights.json`, version 1). Seven shaped beads of two to five acceptance boxes, a few KB of text or five one-line commands, all carried `sp:13` with `sp-minutes` between 11.0 and 13.0, so the split route (trigger 11 minutes on that town) held them again after every manual split.

## Cause

`estimate.Estimate` averages its inputs on the log scale with equal weight (`storypoints.Blend`), and every input is calibrated to the middle of the landed beads, not to small ones:

- The shape model (`Weights.ShapeMinutes`) is driven by text length (`dlen`), test mentions, label count and acceptance boxes. A bead that asks for five commands scores 14.5 minutes, because nothing in the twelve features counts what the bead asks for.
- Jev's `fits_twenty_minutes` maps to 10.9 minutes at p = 0.5; it reports a small bead only when it is confident (1.9 minutes at p of 0.86 or more).
- The embedding ridge did not read the traced bead as small either. None of the three inputs saw a small bead, and none caps the answer.

The second half of the cause was the trigger's placement: 11 minutes against a pooled median of 7.4 and a p70 of 13.0 (measured 2026-11-11, not re-run). Four in ten beads flagged at 15 estimated minutes run long, so raising the trigger does not separate them; the operator's rule is that the trigger is never raised to release a bead.

## Side mechanisms

- `EstimateText` (`internal/storypoints/shape.go`) writes the bead's label list into the first line, so the `sp:`, `sp-rung:` and `sp-minutes:` labels of an earlier estimate feed the next one (`nlab`, `dlen`). Still true on main (checked 2026-12-02). Removing them lowered one bead's shape input by 5%.
- `boxes` counts acceptance checkboxes and the shape template asks for one per gate, so a five-command bead scores 4 against a training mean of 2.9. `dlen` and the Size section are measured as plain text.
- Not re-checked since: whether a bead carrying the split label is still re-estimated (`specEstimateAheadPick`, `internal/cmd/spec_estimate_ahead.go`).

## Fixes proposed and what happened

- **A. A size input.** A fourth input from the work the bead's own text lists, used as a cap on the blend. Shipped as gt-uya91p: `sizeMinutes` in `internal/storypoints/estimate/size.go` takes the largest fenced list of three or more commands or paths, gives `2 + 1.5 × items` minutes (five items: 9.5), and applies only when the bead has at most four acceptance boxes. It lowers an estimate and never raises one.
- **B. Refit or clip the shape weights.** Not found on main: `model.go` has no clip, and the retrain (`gt metrics storypoints-train`) does not refit the Jev knots. It needs a corpus of landed small beads.
- **C. Weight the nearest past beads into the number.** Not built: `nearest.Nearest` only names neighbours in the note ("hm does not set the number"). hm analogy alone measured the weakest of the inputs (rank correlation 0.27 to 0.29).

## Not determined at the time

The embed and Jev components of past estimates could not be read: no estimate log existed on 2026-11-14 (it has since been added, gt-a86xuu, `internal/storypoints/estlog`), the sandbox could not reach the embedder, and the battery's key was absent. The shape component was confirmed by a forced `--dry-run` estimate that fell to rung `shape`.
