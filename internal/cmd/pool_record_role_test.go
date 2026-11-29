package cmd

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/tmux"
)

// roleReadLister is a sessionLister whose GetEnvironment answers one fixed
// value and error, standing in for a tmux client that cannot reach a sandbox.
type roleReadLister struct {
	value string
	err   error
}

func (f roleReadLister) ListSessions() ([]string, error) { return nil, nil }

func (f roleReadLister) GetEnvironment(string, string) (string, error) { return f.value, f.err }

func (f roleReadLister) GetSessionCreatedTime(string) (time.Time, error) { return time.Time{}, nil }

func TestPoolRecordRoleLister(t *testing.T) {
	t.Parallel()

	const seat = "gt-toast"
	gatewayErr := errors.New("Unknown gateway k8s")
	goneErr := fmt.Errorf("show-environment: %w", tmux.ErrSessionNotFound)
	recorded := session.SandboxRecord{Session: seat, Rig: "gastown", Polecat: "toast"}

	for _, tc := range []struct {
		name    string
		key     string
		record  bool // write the seat's record into the town
		value   string
		err     error
		want    string
		wantErr error
	}{
		{"recorded seat", "GT_ROLE", true, "", gatewayErr, "gastown/polecats/toast", nil},
		{"session not found", "GT_ROLE", true, "stale", goneErr, "stale", goneErr},
		{"another key", "GT_AGENT", true, "", gatewayErr, "", gatewayErr},
		{"successful read", "GT_ROLE", true, "gastown/polecats/other", nil, "gastown/polecats/other", nil},
		{"no record", "GT_ROLE", false, "", gatewayErr, "", gatewayErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			if tc.record {
				if err := session.WriteSandboxRecord(townRoot, recorded); err != nil {
					t.Fatalf("WriteSandboxRecord: %v", err)
				}
			}
			lister := recordRoleLister{
				sessionLister: roleReadLister{value: tc.value, err: tc.err},
				townRoot:      townRoot,
			}
			got, err := lister.GetEnvironment(seat, tc.key)
			if got != tc.want || err != tc.wantErr {
				t.Errorf("GetEnvironment(%q, %q) = (%q, %v), want (%q, %v)", seat, tc.key, got, err, tc.want, tc.wantErr)
			}
		})
	}
}
