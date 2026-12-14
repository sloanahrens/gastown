package doltsquash

import (
	"context"
	"fmt"
	"time"
)

// point is main's commit at the cut, whose tree the squash commit holds.
type point struct {
	Initial, At, AuthorDate string
	Squashed                int64
}

func cutPoint(ctx context.Context, s *designStep, cut time.Time) (point, error) {
	initial, err := s.scalar(ctx, "SELECT commit_hash FROM dolt_log('main') ORDER BY date ASC LIMIT 1")
	if err != nil {
		return point{}, err
	}
	if err := checkCommitHash("main's initial commit", initial); err != nil {
		return point{}, err
	}
	row := fmt.Sprintf("SELECT commit_hash, author_date FROM dolt_log('main') WHERE author_date <= %s ORDER BY commit_order DESC LIMIT 1", quoteLiteral(formatCut(cut)))
	rows, err := s.exec(ctx, row)
	if err != nil {
		return point{}, err
	}
	if len(rows.Data) != 1 || len(rows.Data[0]) != 2 {
		return point{}, fmt.Errorf("doltsquash: statement %d (%s): want one commit_hash, author_date row", s.n, shortStatement(row))
	}
	at, authorDate := rows.Data[0][0], rows.Data[0][1]
	if at == initial {
		return point{}, fmt.Errorf("doltsquash: cut commit %s is main's initial commit", at)
	}
	count := fmt.Sprintf("SELECT COUNT(*) FROM dolt_log('main') WHERE author_date <= %s AND commit_hash <> %s", quoteLiteral(formatCut(cut)), quoteLiteral(initial))
	squashed, err := s.number(ctx, count)
	if err != nil {
		return point{}, err
	}
	if squashed == 0 {
		return point{}, fmt.Errorf("doltsquash: no commit on main at or before %s follows the initial commit", formatCut(cut))
	}
	return point{Initial: initial, At: at, AuthorDate: authorDate, Squashed: squashed}, nil
}
