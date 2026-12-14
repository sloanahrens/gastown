package doltsquash

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// mark is what a stopped run's squash commit records: the main commit its
// tree holds and when the run cut history.
type mark struct {
	Through string
	Cut     time.Time
}

const sqlCompactWorkLog = "SELECT message FROM dolt_log('compact-work') ORDER BY commit_order ASC LIMIT 2"

// squashMark cleans a stopped run's compact-work and reads its squash
// commit's mark, reporting false with no error when no parseable mark names a
// commit main holds; a failed statement is an error.
func squashMark(ctx context.Context, s *designStep) (mark, bool, error) {
	if _, err := s.exec(ctx, "CALL DOLT_CHECKOUT('compact-work')"); err != nil {
		return mark{}, false, err
	}
	merging, err := s.scalar(ctx, "SELECT is_merging FROM dolt_merge_status")
	if err != nil {
		return mark{}, false, err
	}
	if merging != "0" && merging != "1" {
		return mark{}, false, fmt.Errorf("doltsquash: statement %d (SELECT is_merging FROM dolt_merge_status) answered %q, want 0 or 1", s.n, merging)
	}
	if merging == "1" {
		if _, err := s.exec(ctx, pickAbortStatement); err != nil {
			return mark{}, false, err
		}
	}
	// compact-work is the run's own branch, so a hard reset loses no committed work.
	if _, err := s.exec(ctx, "CALL DOLT_RESET('--hard')"); err != nil {
		return mark{}, false, err
	}
	messages, err := s.column(ctx, sqlCompactWorkLog)
	if err != nil {
		return mark{}, false, err
	}
	if len(messages) < 2 {
		return mark{}, false, nil
	}
	m, ok := parseSquashMessage(messages[1])
	if !ok {
		return mark{}, false, nil
	}
	count, err := s.number(ctx, fmt.Sprintf("SELECT COUNT(*) FROM dolt_log('main') WHERE commit_hash = %s", quoteLiteral(m.Through)))
	if err != nil {
		return mark{}, false, err
	}
	if count != 1 {
		return mark{}, false, nil
	}
	return m, true, nil
}

// parseSquashMessage reads the message SquashAtCut writes, whose cut stamp is UTC.
func parseSquashMessage(message string) (mark, bool) {
	rest, ok := strings.CutPrefix(message, "squash: history through ")
	if !ok {
		return mark{}, false
	}
	through, cutText, ok := strings.Cut(rest, " cut ")
	if !ok || checkCommitHash("the squash message's through hash", through) != nil {
		return mark{}, false
	}
	cut, err := time.ParseInLocation("2006-01-02 15:04:05", cutText, time.UTC)
	if err != nil {
		return mark{}, false
	}
	return mark{Through: through, Cut: cut}, true
}
