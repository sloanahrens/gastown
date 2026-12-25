package daemon

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
)

// TestOverrunUnreadSandbox: a sandbox seat's work read through a handle that is
// not its sandbox clone is refused, a lookup that fails is refused, and a
// sandbox clone handle or a host seat passes.
func TestOverrunUnreadSandbox(t *testing.T) {
	t.Parallel()
	seat := overrunSeat{Rig: "gastown", Polecat: "nux"}
	unlabeled := func(g daemonGit) daemonGit { return g }
	tests := []struct {
		name     string
		agent    string // the agent the seat's intent record names
		settings string // "" is staleHookSettings
		handle   func(daemonGit) daemonGit
		wantErr  string // "" for nil
		wrapped  bool   // the error wraps the lookup's own error
	}{
		{name: "openshell seat on host handle", agent: "deepseek-flash-sandbox", handle: labelOverrunHostGit,
			wantErr: "sandbox seat gastown/nux has no sandbox record"},
		{name: "openshell seat on unlabeled handle", agent: "deepseek-flash-sandbox", handle: unlabeled,
			wantErr: "sandbox seat gastown/nux has no sandbox record"},
		{name: "openshell seat on sandbox clone", agent: "deepseek-flash-sandbox", handle: labelOverrunSandboxGit},
		{name: "host seat on host handle", agent: "deepseek-flash", handle: labelOverrunHostGit},
		{name: "lookup fails", agent: "deepseek-flash-sandbox", settings: "{", handle: labelOverrunHostGit,
			wantErr: "checking whether gastown/nux is a sandbox seat", wrapped: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			settings := tc.settings
			if settings == "" {
				settings = staleHookSettings
			}
			writeTownFile(t, town, "settings/config.json", settings)
			seatrecord.Write(t, town, seat.Rig, seat.Polecat, seatrecord.Fields{Agent: tc.agent})
			d := &Daemon{config: &Config{TownRoot: town}}

			err := d.overrunUnreadSandbox(tc.handle(&pushStubGit{}), seat)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("overrunUnreadSandbox = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("overrunUnreadSandbox = nil, want an error containing %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("overrunUnreadSandbox = %q, want it to contain %q", err, tc.wantErr)
			}
			if tc.wrapped && errors.Unwrap(err) == nil {
				t.Errorf("overrunUnreadSandbox = %q wraps nothing, want the lookup's error", err)
			}
		})
	}
}

// TestOverrunSaveRefusesASandboxSeatItDidNotRead: the save of an openshell seat
// with no sandbox record is refused at the read stage, though its handle reads
// clean with origin at the branch tip, where the host stub would report the
// work saved. A host seat with the same clean handle still saves.
func TestOverrunSaveRefusesASandboxSeatItDidNotRead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		agent   string // the agent the seat's intent record names
		wantErr bool   // a read-stage refusal; false for a save that succeeds
	}{
		{name: "openshell seat with no sandbox record", agent: "deepseek-flash-sandbox", wantErr: true},
		{name: "host seat", agent: "deepseek-flash"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newResetWorld(t)
			w.pushKeptBranch(t)
			writeTownFile(t, w.d.config.TownRoot, "settings/config.json", staleHookSettings)
			seatrecord.Write(t, w.d.config.TownRoot, stopSeat.Rig, stopSeat.Polecat, seatrecord.Fields{Agent: tc.agent})
			clean := w.git()
			w.d.overrunSeatGitFn = func(overrunSeat) (daemonGit, error) { return clean, nil }

			_, err := w.d.overrunSaveWork(stopSeat)
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("save = %v, want nil", err)
				}
				return
			}
			if got := overrunFailedStage(err); got != "read" {
				t.Fatalf("save = %v (stage %q), want a save refused at the read stage", err, got)
			}
		})
	}
}
