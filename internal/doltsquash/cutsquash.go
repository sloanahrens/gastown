package doltsquash

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// CutResult is what SquashAtCut did: main's commit at the cut and count folded.
type CutResult struct {
	At       string
	Squashed int64
}

// SquashAtCut makes compact-work one commit holding main's tree at the cut;
// the date is author_date with its space as T (Dolt 2.7.2 refuses a space,
// zone-less reads as UTC). A cutPoint error makes no branch. Run calls it as
// design step 4, then catches up from the commit it returns.
func SquashAtCut(ctx context.Context, ex Exec, before Before, cut time.Time) (CutResult, error) {
	if err := checkCommitHash("the recorded main tip", before.Tip); err != nil {
		return CutResult{}, err
	}
	s := &designStep{ex: ex}
	p, err := cutPoint(ctx, s, cut)
	if err != nil {
		return CutResult{}, err
	}
	message := fmt.Sprintf("squash: history through %s cut %s", p.At, formatCut(cut))
	for _, statement := range []string{
		fmt.Sprintf("CALL DOLT_BRANCH('compact-base', %s)", quoteLiteral(p.Initial)),
		fmt.Sprintf("CALL DOLT_BRANCH('compact-work', %s)", quoteLiteral(p.At)),
		"CALL DOLT_CHECKOUT('compact-work')",
		"CALL DOLT_RESET('--soft', 'compact-base')",
		fmt.Sprintf("CALL DOLT_COMMIT('-A', '--date', %s, '-m', %s)", quoteLiteral(strings.Replace(p.AuthorDate, " ", "T", 1)), quoteLiteral(message)),
	} {
		if _, err := s.exec(ctx, statement); err != nil {
			return CutResult{}, err
		}
	}
	return CutResult{At: p.At, Squashed: p.Squashed}, nil
}
