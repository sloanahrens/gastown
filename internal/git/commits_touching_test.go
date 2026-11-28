package git

import "testing"

// CommitsTouching sends rev-list the range with every pathspec after --, and
// returns git's count. A missing pathspec, a failed rev-list and an unreadable
// count are errors, so zero is the answer only when git said so (gt-mape5m).
func TestCommitsTouching(t *testing.T) {
	t.Parallel()

	const call = "rev-list --count --no-merges origin/main..abc123 -- cmd/gt internal/git"
	paths := []string{"cmd/gt", "internal/git"}

	tests := []struct {
		name      string
		pathspecs []string
		reply     reply
		want      int
		wantErr   bool
	}{
		{name: "counts commits touching the paths", pathspecs: paths, reply: ok("3\n"), want: 3},
		{name: "no pathspec is refused", reply: ok("0\n"), wantErr: true},
		{name: "rev-list fails", pathspecs: paths, reply: fail(128, "fatal: bad revision"), wantErr: true},
		{name: "unreadable count", pathspecs: paths, reply: ok("not a number\n"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newScripted(map[string]reply{call: tt.reply})
			g := newTestGit(t, s)

			got, err := g.CommitsTouching("origin/main", "abc123", tt.pathspecs...)
			if (err != nil) != tt.wantErr {
				t.Fatalf("CommitsTouching error = %v, want an error: %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("CommitsTouching = %d, want %d", got, tt.want)
			}
			if len(tt.pathspecs) == 0 {
				if sent := s.sent(); len(sent) != 0 {
					t.Errorf("sent %q, want no git call without a pathspec", sent)
				}
				return
			}
			if !s.hasSent(call) {
				t.Errorf("git calls = %q, want %q", s.sent(), call)
			}
		})
	}
}
