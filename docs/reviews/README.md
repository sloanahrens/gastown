# Reviews

A review document here records a second look at a head that already landed. The
landing worker writes it. It ends in one verdict line:

    POLECAT REVIEW <head sha, at least 7 hex digits> PASS
    POLECAT REVIEW <head sha> FAIL: <the defect>

`land.PolecatReviewVerdict` (internal/land/work.go, `PolecatReviewMarker`) reads
the latest line that names the head. Findings are filed as beads; the document
does not track them.

The 2026-10-26 reports were removed once every finding was a bead. Read one with
`git show $(git log -1 --diff-filter=D --format=%H -- docs/reviews)^:docs/reviews/<file>`.
