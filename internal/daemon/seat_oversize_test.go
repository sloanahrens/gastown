package daemon

import (
	"errors"
	"testing"
)

type seatCountGit struct {
	daemonGit
	base, head string
	added      int
	err        error
}

func (g *seatCountGit) AddedLinesBetween(base, head string) (int, error) {
	g.base, g.head = base, head
	return g.added, g.err
}

func TestSeatAddedLines(t *testing.T) {
	t.Parallel()
	diffErr := errors.New("diff failed")
	cases := []struct {
		name    string
		g       daemonGit
		want    int
		wantErr bool
		isErr   error
	}{
		{"count between origin target and head", &seatCountGit{added: 42}, 42, false, nil},
		{"count error is returned", &seatCountGit{err: diffErr}, 0, true, diffErr},
		{"handle without the method", struct{ daemonGit }{}, 0, true, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := seatAddedLines(tc.g, "main", "abc123"); got != tc.want || (err != nil) != tc.wantErr || (tc.isErr != nil && !errors.Is(err, tc.isErr)) {
				t.Fatalf("seatAddedLines() = %d, %v; want %d, error=%v", got, err, tc.want, tc.wantErr)
			} else if c, ok := tc.g.(*seatCountGit); ok && (c.base != "refs/remotes/origin/main" || c.head != "abc123") {
				t.Errorf("asked between %q and %q", c.base, c.head)
			}
		})
	}
}
