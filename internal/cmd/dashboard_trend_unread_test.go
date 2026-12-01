package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/dashboard"
)

// The Landings feed says when it could not read the daemon log, rather than
// reporting no rejections (gt-st4dqq). Each row drives trendInputs with a daemon
// log in a state the scan cannot read, or can, and checks what the trend names
// as unread and what the scan still returns.

func TestDashboardTrendUnreadNamesTheDaemonLog(t *testing.T) {
	t.Parallel()
	since := omRotatedNow.Add(-48 * time.Hour)
	cases := []struct {
		name        string
		live        func(t *testing.T) string
		wantRejects int
		wantUnread  []string
	}{
		{
			name: "live log cannot be opened",
			live: func(t *testing.T) string {
				// A symlink to itself: open fails, so the scan reports it.
				path := filepath.Join(t.TempDir(), "daemon.log")
				if err := os.Symlink(path, path); err != nil {
					t.Fatal(err)
				}
				return path
			},
			wantRejects: 0,
			wantUnread:  []string{"daemon log"},
		},
		{
			name: "rotated log cannot be read",
			live: func(t *testing.T) string {
				log := omRotatedDir(t, omRotatedRejectLine("gt-live", "2026/10/31 19:30:00"))
				// Not gzip: the rotated backup's header check fails.
				bad := filepath.Join(filepath.Dir(log), "daemon-2026-10-31T23-19-47.000.log.gz")
				if err := os.WriteFile(bad, []byte("not gzip\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				return log
			},
			// The live log's rejection is still returned beside the error.
			wantRejects: 1,
			wantUnread:  []string{"daemon log"},
		},
		{
			name: "log reads",
			live: func(t *testing.T) string {
				return omRotatedDir(t, omRotatedRejectLine("gt-live", "2026/10/31 19:30:00"))
			},
			wantRejects: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := omRotatedReader(tc.live(t))
			_, rejects, logErr := r.trendInputs(since)
			if len(rejects) != tc.wantRejects {
				t.Fatalf("trendInputs returned %d rejections, want %d: %+v", len(rejects), tc.wantRejects, rejects)
			}
			tr := &dashboard.Trend{}
			markTrendUnread(tr, logErr)
			if !reflect.DeepEqual(tr.Unread, tc.wantUnread) {
				t.Fatalf("trend Unread = %q, want %q (scan error: %v)", tr.Unread, tc.wantUnread, logErr)
			}
			raw, err := json.Marshal(tr)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			_, encoded := fields["unread"]
			if encoded != (len(tc.wantUnread) > 0) {
				t.Fatalf("encoded trend carries an unread field = %t, want %t: %s", encoded, len(tc.wantUnread) > 0, raw)
			}
		})
	}
}
