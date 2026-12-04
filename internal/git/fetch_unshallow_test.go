package git

import (
	"strings"
	"testing"
	"time"
)

// TestFetchUnshallow pins that FetchUnshallow runs one fetch --unshallow for
// the named refspec under the caller's timeout, and that a failed fetch returns
// its error rather than nil. A nil return on a failed fetch would let a caller
// go on as if the history had been completed.
func TestFetchUnshallow(t *testing.T) {
	t.Parallel()

	const (
		call    = "fetch --unshallow --no-tags origin +refs/heads/main:refs/remotes/origin/main"
		refspec = "+refs/heads/main:refs/remotes/origin/main"
		timeout = 90 * time.Second
	)
	tests := []struct {
		name    string
		reply   reply
		wantErr bool
	}{
		{name: "fetch completes", reply: ok("")},
		{name: "fetch fails", reply: fail(128, "fatal: unable to access 'https://example.invalid/repo.git/': Could not resolve host"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newScripted(map[string]reply{call: tt.reply})

			err := newTestGit(t, s).FetchUnshallow("origin", refspec, timeout)
			if (err != nil) != tt.wantErr {
				t.Fatalf("FetchUnshallow error = %v, want an error: %v", err, tt.wantErr)
			}
			c, found := s.sentCall(call)
			if !found {
				t.Fatalf("calls %q lack %q", s.sent(), call)
			}
			if got := strings.Join(c.args, " "); got != call {
				t.Errorf("fetch args = %q, want %q", got, call)
			}
			if c.timeout != timeout {
				t.Errorf("fetch ran with timeout %v, want the caller's %v", c.timeout, timeout)
			}
		})
	}
}
