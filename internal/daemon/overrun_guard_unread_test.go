package daemon

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/session"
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

// TestOverrunStopResumesAfterItsSandboxIsGone: a resumed stop whose save is
// recorded and whose openshell seat has no sandbox record skips the late check
// and pushes, on a listed rig and on an unlisted one no record names. A record
// present, a failed read or lookup, a session name that is not a sandbox name,
// a record the scan found and a host seat keep the check.
func TestOverrunStopResumesAfterItsSandboxIsGone(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		prefix   string // the registry prefix of a listed rig; "" is overrunStopPrefix
		unlisted bool   // the rig is not in the registry, so the scan finds its record
		record   bool
		settings string
		readErr  bool
		host     bool // the seat records a host agent, so it is not an openshell seat
		wantSkip bool
	}{
		{name: "sandbox record gone", settings: staleHookSettings, wantSkip: true},
		{name: "record present", settings: staleHookSettings, record: true},
		{name: "record read fails", settings: staleHookSettings, readErr: true},
		{name: "seat lookup fails", settings: "{"},
		{name: "listed rig, session name not a sandbox name", settings: staleHookSettings, prefix: "bad prefix"},
		{name: "unlisted rig, no record", settings: staleHookSettings, unlisted: true, wantSkip: true},
		{name: "unlisted rig, record found by the scan", settings: staleHookSettings, unlisted: true, record: true},
		{name: "host seat, no record", settings: staleHookSettings, host: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newResetWorld(t)
			writeWorkFiles(t, w.work, map[string]string{"late.txt": "late\n"})
			w.d.overrunSeatGitFn = func(overrunSeat) (daemonGit, error) { return labelOverrunHostGit(w.git()), nil }
			reg := session.NewPrefixRegistry()
			if !tc.unlisted {
				prefix := overrunStopPrefix
				if tc.prefix != "" {
					prefix = tc.prefix
				}
				reg.Register(prefix, stopSeat.Rig)
			}
			w.d.prefixRegistryFn = func() *session.PrefixRegistry { return reg }
			writeTownFile(t, w.d.config.TownRoot, "settings/config.json", tc.settings)
			agent := "deepseek-flash-sandbox"
			if tc.host {
				agent = "deepseek-flash"
			}
			seatrecord.Write(t, w.d.config.TownRoot, stopSeat.Rig, stopSeat.Polecat, seatrecord.Fields{Agent: agent})
			if tc.record {
				seedStopSandboxRecord(t, w.d)
			}
			if tc.readErr {
				w.d.readSandboxRecord = func(string, string) (session.SandboxRecord, bool, error) {
					return session.SandboxRecord{}, false, errors.New("record unreadable")
				}
			}
			f := newOverrunFake(20*time.Minute, stopSeat)
			f.now = overrunSlung.Add(21 * time.Minute)
			f.removeSandbox = func(overrunSeat) error { return nil }
			at := overrunSlung.Add(20 * time.Minute)
			st := overrunState{Bead: stopSeat.Bead, Rig: stopSeat.Rig, Polecat: stopSeat.Polecat, Branch: stopSeat.Branch,
				Elapsed: 20 * time.Minute, StopBeganAt: at, SavedAt: at.Add(time.Second), SessionStoppedAt: at.Add(2 * time.Second)}
			if err := writeOverrunState(w.d.config.TownRoot, st); err != nil {
				t.Fatal(err)
			}
			saves := 0
			s := f.seams()
			s.saveWork = func(seat overrunSeat) (overrunSave, error) {
				saves++
				return w.d.overrunSaveWork(seat)
			}

			w.d.runOverrunGuard(s)

			pushed := slices.Contains(f.calls, "push "+stopSeat.Rig+"/"+stopSeat.Polecat)
			if tc.wantSkip {
				if saves != 0 {
					t.Errorf("saveWork called %d times, want none: the sandbox record is gone and the save stands", saves)
				}
				if !pushed {
					t.Errorf("calls = %q, want the stop to go on to the push", f.calls)
				}
				if !strings.Contains(w.log.String(), "sandbox record is gone and the save stands") {
					t.Errorf("log lacks the record-gone line:\n%s", w.log.String())
				}
				if !strings.Contains(w.log.String(), "the state after the save was NOT read") {
					t.Errorf("log lacks the NOT read clause:\n%s", w.log.String())
				}
				return
			}
			if tc.host {
				if saves != 1 || !pushed {
					t.Errorf("saveWork called %d times, pushed %v, calls %q; want the host seat's late check to save once and go on to the push", saves, pushed, f.calls)
				}
				return
			}
			if saves != 1 || pushed {
				t.Errorf("saveWork called %d times, pushed %v, calls %q; want the late check to call saveWork once and hold the stop", saves, pushed, f.calls)
			}
		})
	}
}
