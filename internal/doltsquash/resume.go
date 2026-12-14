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

// resume is where a stopped run's picks got to: From is the main commit the
// next pick continues after; Cut is the cut the run recorded.
type resume struct {
	From string
	Cut  time.Time
}

const sqlSquashCommitLog, sqlCompactWorkHead, sqlCompactRangeCount = "SELECT message FROM dolt_log('compact-base..compact-work') ORDER BY commit_order ASC LIMIT 1", "SELECT author_date, message, commit_order FROM dolt_log('compact-work') ORDER BY commit_order DESC LIMIT 1", "SELECT COUNT(*) FROM dolt_log('compact-base..compact-work')"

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
	// The hard reset is deliberate: compact-work is the run's own branch, so it loses no committed work.
	if _, err := s.exec(ctx, "CALL DOLT_RESET('--hard')"); err != nil {
		return mark{}, false, err
	}
	messages, err := s.column(ctx, sqlSquashCommitLog)
	if err != nil {
		return mark{}, false, err
	}
	if len(messages) != 1 {
		return mark{}, false, nil
	}
	m, ok := parseSquashMessage(messages[0])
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

// resumePoint reads where a stopped run's picks got to: only the squash commit
// resumes from Through, otherwise from the head pick's main commit.
func resumePoint(ctx context.Context, s *designStep) (resume, bool, error) {
	m, ok, err := squashMark(ctx, s)
	if err != nil || !ok {
		return resume{}, false, err
	}
	rows, err := s.exec(ctx, sqlCompactWorkHead)
	if err != nil {
		return resume{}, false, err
	}
	if len(rows.Data) != 1 || len(rows.Data[0]) != 3 {
		return resume{}, false, fmt.Errorf("doltsquash: statement %d (%s): want one author_date, message, commit_order row", s.n, shortStatement(sqlCompactWorkHead))
	}
	count, err := s.number(ctx, sqlCompactRangeCount)
	if err != nil {
		return resume{}, false, err
	}
	if count == 1 {
		return resume{From: m.Through, Cut: m.Cut}, true, nil
	}
	authorDate, message := rows.Data[0][0], rows.Data[0][1]
	statement := fmt.Sprintf("SELECT commit_hash FROM dolt_log(%s) WHERE author_date = %s AND message = %s", quoteLiteral(m.Through+"..main"), quoteLiteral(authorDate), quoteLiteral(message))
	matches, err := s.column(ctx, statement)
	if err != nil {
		return resume{}, false, err
	}
	if len(matches) != 1 {
		return resume{}, false, nil
	}
	if err := checkCommitHash("the picked commit on main", matches[0]); err != nil {
		return resume{}, false, err
	}
	return resume{From: matches[0], Cut: m.Cut}, true, nil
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
