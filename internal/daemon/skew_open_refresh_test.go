package daemon

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

// skewOpenRefreshDaemon answers the refresh-bead list through the bd seam with
// the JSON bd list prints, or with listErr.
func skewOpenRefreshDaemon(t *testing.T, listJSON string, listErr error) *Daemon {
	d := imagePinsTestDaemonFor(&Config{TownRoot: t.TempDir()}, io.Discard)
	d.imagePinsBeadRunner = func(context.Context, string, []string, []string) ([]byte, []byte, error) {
		return []byte(listJSON), nil, listErr
	}
	return d
}

// TestSkewOpenRefreshLine: an open refresh bead returns one line naming its id;
// an empty list, or only closed beads, returns an empty string.
func TestSkewOpenRefreshLine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, list, wantID string }{
		{"no refresh bead", "[]", ""},
		{"only closed beads", `[{"id":"gt-r1","status":"closed","created_at":"2026-12-25T10:00:00Z"}]`, ""},
		{"an open bead among closed", `[{"id":"gt-r1","status":"closed","created_at":"2026-12-25T10:00:00Z"},{"id":"gt-r2","status":"open","created_at":"2026-12-25T10:00:00Z"}]`, "gt-r2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := skewOpenRefreshDaemon(t, tc.list, nil).skewOpenRefresh()
			if err != nil {
				t.Fatalf("skewOpenRefresh: %v", err)
			}
			if (tc.wantID == "") != (got == "") || strings.Contains(got, "\n") || !strings.Contains(got, tc.wantID) {
				t.Errorf("skewOpenRefresh = %q, want one line naming %q, empty for none", got, tc.wantID)
			}
		})
	}
}

// TestSkewOpenRefreshListFailure: a bead list that fails returns the error and
// an empty line.
func TestSkewOpenRefreshListFailure(t *testing.T) {
	t.Parallel()
	got, err := skewOpenRefreshDaemon(t, "", errors.New("bd unreachable")).skewOpenRefresh()
	if err == nil || got != "" || !strings.Contains(err.Error(), "bd unreachable") {
		t.Fatalf("skewOpenRefresh = (%q, %v), want an empty line and an error naming the cause", got, err)
	}
}
