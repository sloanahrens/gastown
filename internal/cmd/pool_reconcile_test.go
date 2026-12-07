package cmd

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/session"
)

// TestPoolReconcile compares fake running sandboxes with fake counted seats.
// Each row names one state the comparison must answer.
func TestPoolReconcile(t *testing.T) {
	t.Parallel()
	live := poolSession{name: "gt-live", agent: "a", sandbox: "gt-live"}
	deadHooked := poolSession{name: "dead/gt/ember", agent: "a", sandbox: "gt-ember", deadHooked: true}
	claim := poolSession{name: "pool-claim/x", agent: "a", claim: true}
	// landing sets sandbox on purpose. A landing seat has none by kind, but
	// poolReconcile skips one whatever the field holds, so this row proves the
	// landing flag, not an empty name, keeps its sandbox uncounted.
	landing := poolSession{name: "landing/gt/pike", agent: "a", sandbox: "gt-pike", landing: true}
	parked := poolSession{name: "gt-parked", agent: "a", sandbox: "gt-parked", parkedStale: true}
	tests := []struct {
		name          string
		counted       []poolSession
		running       []string
		wantUncounted []string
		wantNoSandbox []string
	}{
		{
			name:    "counted seat with its sandbox is in neither list",
			counted: []poolSession{live},
			running: []string{"gt-live"},
		},
		{
			name:          "running sandbox with no counted seat is uncounted",
			counted:       []poolSession{live},
			running:       []string{"gt-live", "gt-stray"},
			wantUncounted: []string{"gt-stray"},
		},
		{
			name:          "counted dead-hooked seat with no sandbox is in NoSandbox",
			counted:       []poolSession{deadHooked},
			wantNoSandbox: []string{"gt-ember"},
		},
		{
			// A dead-hooked seat's name is dead/<rig>/<polecat>; its sandbox is
			// named for the session the seat no longer has, so a running one is
			// the same seat and not an uncounted sandbox beside it (gt-nsbeg9).
			name:    "dead-hooked seat whose sandbox still runs is in neither list",
			counted: []poolSession{deadHooked},
			running: []string{"gt-ember"},
		},
		{
			name:    "claim and landing seats with no sandbox are not listed",
			counted: []poolSession{claim, landing},
		},
		{
			name:          "landing seat's running sandbox is uncounted",
			counted:       []poolSession{landing},
			running:       []string{"gt-pike"},
			wantUncounted: []string{"gt-pike"},
		},
		{
			name:    "released parked seat with no sandbox is not listed",
			counted: []poolSession{parked},
		},
		{
			name:          "sandbox of a released parked seat is uncounted",
			counted:       []poolSession{parked},
			running:       []string{"gt-parked"},
			wantUncounted: []string{"gt-parked"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := poolReconcile(tc.counted, tc.running)
			if !reflect.DeepEqual(got.Uncounted, tc.wantUncounted) {
				t.Errorf("Uncounted = %v, want %v", got.Uncounted, tc.wantUncounted)
			}
			if !reflect.DeepEqual(got.NoSandbox, tc.wantNoSandbox) {
				t.Errorf("NoSandbox = %v, want %v", got.NoSandbox, tc.wantNoSandbox)
			}
		})
	}
}

// TestPoolReconcileNotesOfNamesEachSeatWithItsDisposition is the note formatter:
// every seat the comparison named prints with the word `gt polecat list` reports
// for it — its reuse status when it has one, else its verdict — and a seat whose
// own state cannot be read, or cannot be resolved to a rig, still prints, as
// unknown. A clean reading prints nothing.
func TestPoolReconcileNotesOfNamesEachSeatWithItsDisposition(t *testing.T) {
	t.Parallel()
	reusable := polecat.WorkstateDisposition{ReuseStatus: "idle-pr-open", Verdict: polecat.WorkstateVerdictPendingMR}
	working := polecat.WorkstateDisposition{Verdict: polecat.WorkstateVerdictWorking}
	seats := map[string]polecat.WorkstateDisposition{"gastown/ember": reusable, "gastown/stray": working}
	dispose := func(rig, name string) (polecat.WorkstateDisposition, error) {
		if rig != "gastown" {
			return polecat.WorkstateDisposition{}, errors.New("no such rig")
		}
		if d, ok := seats[rig+"/"+name]; ok {
			return d, nil
		}
		return polecat.WorkstateDisposition{}, errors.New("unreadable seat")
	}
	seatOf := func(sandbox string) (string, string, bool) {
		if sandbox == "gt-nowhere" {
			return "", "", false
		}
		return "gastown", sandbox[len("gt-"):], true
	}
	tests := []struct {
		name string
		r    poolReconciled
		want []string
	}{
		{
			name: "a clean reading prints nothing",
			want: nil,
		},
		{
			name: "the uncounted sandbox prints its reuse status and the counted seat its verdict",
			r:    poolReconciled{Uncounted: []string{"gt-ember"}, NoSandbox: []string{"gt-stray"}},
			want: []string{"uncounted sandboxes: gt-ember:idle-pr-open", "counted without a sandbox: gt-stray:WORKING"},
		},
		{
			name: "a seat with no rig is named and unknown",
			r:    poolReconciled{Uncounted: []string{"gt-nowhere"}},
			want: []string{"uncounted sandboxes: gt-nowhere:unknown"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := poolReconcileNotesOf(tc.r, seatOf, dispose).Lines()
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("notes = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestPoolReconcileSubmittedWord: a SUBMITTED seat prints "landing", as the one
// word that differs from `gt polecat list`, and a reuse status prints the class
// recoveryClass names for it.
func TestPoolReconcileSubmittedWord(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		d    polecat.WorkstateDisposition
		want string
	}{
		{"submitted with a reuse status is landing", polecat.WorkstateDisposition{Verdict: polecat.WorkstateVerdictSubmitted, ReuseStatus: "idle-submitted"}, "landing"},
		{"an idle-recovery seat with no failing git check is needs-recovery", polecat.WorkstateDisposition{Verdict: polecat.WorkstateVerdictNeedsRecovery, ReuseStatus: "idle-recovery-needed"}, "needs-recovery"},
		{"an idle-recovery seat whose one blocker is a failed git check is ending", polecat.WorkstateDisposition{Verdict: polecat.WorkstateVerdictNeedsRecovery, ReuseStatus: "idle-recovery-needed", Reason: "git-check-failed", Blockers: []string{"git_state=unknown"}}, "ending"},
		{"needs-recovery with no reuse status prints its verdict", polecat.WorkstateDisposition{Verdict: polecat.WorkstateVerdictNeedsRecovery}, polecat.WorkstateVerdictNeedsRecovery},
		{"an empty disposition is unknown", polecat.WorkstateDisposition{}, poolDispositionUnknown},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := poolDispositionWord(tc.d); got != tc.want {
				t.Errorf("poolDispositionWord(%+v) = %q, want %q", tc.d, got, tc.want)
			}
		})
	}
}

// TestRecoveryClass: a counted dead-hooked seat whose only blocker is a failed
// git check names class ending, because the sandbox is ending and the seat
// clears itself, where every other recovery seat names needs-recovery.
func TestRecoveryClass(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		d    polecat.WorkstateDisposition
		want string
	}{
		{"a failed git check with one blocker is ending", polecat.WorkstateDisposition{Verdict: polecat.WorkstateVerdictNeedsRecovery, ReuseStatus: "idle-recovery-needed", Reason: "git-check-failed", Blockers: []string{"git_state=unknown"}}, "ending"},
		{"an unpushed cleanup is needs-recovery", polecat.WorkstateDisposition{Verdict: polecat.WorkstateVerdictNeedsRecovery, ReuseStatus: "idle-recovery-needed", Reason: "cleanup-has_unpushed", Blockers: []string{"cleanup_status=has_unpushed"}}, "needs-recovery"},
		{"a failed git check with two blockers is needs-recovery", polecat.WorkstateDisposition{Verdict: polecat.WorkstateVerdictNeedsRecovery, ReuseStatus: "idle-recovery-needed", Reason: "git-check-failed", Blockers: []string{"git_state=unknown", "cleanup_status=has_unpushed"}}, "needs-recovery"},
		{"another reuse status names its own class", polecat.WorkstateDisposition{Verdict: polecat.WorkstateVerdictSubmitted, ReuseStatus: "idle-submitted"}, "idle-submitted"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := poolSeatState{DeadDisposition: tc.d, DeadRead: true}
			if got := deadSeatClass(state); got != tc.want {
				t.Errorf("deadSeatClass(dead disposition %+v) = %q, want %q", tc.d, got, tc.want)
			}
		})
	}
}

// TestPoolReconcileReadsNotesFailsClosedOnTheListing is the reads: a gateway
// listing that cannot be read is the unavailable note, never an empty
// comparison, and a read set with no census prints nothing at all.
func TestPoolReconcileReadsNotesFailsClosedOnTheListing(t *testing.T) {
	t.Parallel()
	failing := poolReconcileReads{Running: func() ([]string, error) { return nil, errors.New("gateway down") }}
	if got := failing.notes(nil).Lines(); !reflect.DeepEqual(got, []string{"sandbox listing unavailable"}) {
		t.Fatalf("notes on a failed listing = %q, want the unavailable note", got)
	}
	if got := (poolReconcileReads{}).notes(nil).Lines(); len(got) != 0 {
		t.Fatalf("notes with no census read = %q, want none", got)
	}
	reads := 0
	once := poolReconcileReads{Running: func() ([]string, error) { reads++; return []string{"gt-live"}, nil }}
	live := poolSession{name: "gt-live", agent: "a", sandbox: "gt-live"}
	if got := once.notes([]poolSession{live}).Lines(); len(got) != 0 {
		t.Fatalf("notes on a clean reading = %q, want none", got)
	}
	if reads != 1 {
		t.Fatalf("the census was read %d times, want exactly 1", reads)
	}
}

// TestPoolReconcileReadsNotesReadsAnEmptyListingAsNoRunningSandbox: an empty
// gateway listing is no running sandbox, so each counted seat is still named as
// counted without a sandbox. A listing that fails for any other reason is the
// unavailable note, with or without counted seats.
func TestPoolReconcileReadsNotesReadsAnEmptyListingAsNoRunningSandbox(t *testing.T) {
	t.Parallel()
	ember := poolSession{name: "gt-ember", agent: "a", sandbox: "gt-ember"}
	empty := fmt.Errorf("sandbox listing of gateway %q is empty: %w", "gw", session.ErrListingEmpty)
	tests := []struct {
		name    string
		err     error
		counted []poolSession
		want    []string
	}{
		{
			name: "an empty listing with no counted seat prints no note",
			err:  empty,
			want: nil,
		},
		{
			name:    "an empty listing names a counted seat as counted without a sandbox",
			err:     empty,
			counted: []poolSession{ember},
			want:    []string{"counted without a sandbox: gt-ember:unknown"},
		},
		{
			name:    "a listing that fails for another reason is the unavailable note",
			err:     errors.New("gateway down"),
			counted: []poolSession{ember},
			want:    []string{"sandbox listing unavailable"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads := poolReconcileReads{Running: func() ([]string, error) { return nil, tc.err }}
			if got := reads.notes(tc.counted).Lines(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("notes = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestPoolReconcileDispositionWithAnswersTheSeatsStateAndItsError is the
// disposition read the notes name seats with: it returns the seat's own state,
// and a failed read is returned rather than read as an empty disposition (which
// the note would print as unknown only by accident).
func TestPoolReconcileDispositionWithAnswersTheSeatsStateAndItsError(t *testing.T) {
	t.Parallel()
	want := polecat.WorkstateDisposition{Verdict: polecat.WorkstateVerdictWorking}
	read := func(string, string) (poolSeatState, error) {
		return poolSeatState{Disposition: want}, nil
	}
	got, err := poolReconcileDispositionWith(read)("gastown", "ember")
	if err != nil || got.Verdict != want.Verdict {
		t.Fatalf("disposition = %+v, %v, want verdict %q and no error", got, err, want.Verdict)
	}
	failing := func(string, string) (poolSeatState, error) {
		return poolSeatState{}, errors.New("beads down")
	}
	if _, err := poolReconcileDispositionWith(failing)("gastown", "ember"); err == nil {
		t.Fatal("a failed seat-state read returned no error")
	}
	if poolReconcileDispositionWith(nil) != nil {
		t.Fatal("no seat-state read answered a disposition")
	}
}

// TestPoolReconcileSubmittedSeatDisposition: a submitted sandbox seat answers its
// sessionless disposition, any other seat its live read, and a failed read is an error.
func TestPoolReconcileSubmittedSeatDisposition(t *testing.T) {
	t.Parallel()
	live := polecat.WorkstateDisposition{Verdict: polecat.WorkstateVerdictWorking}
	dead := polecat.WorkstateDisposition{Verdict: polecat.WorkstateVerdictSubmitted, ReuseStatus: "idle-submitted"}
	tests := []struct {
		name    string
		state   poolSeatState
		err     error
		want    polecat.WorkstateDisposition
		wantErr bool
	}{
		{"a submitted seat answers its dead disposition", poolSeatState{Disposition: live, DeadDisposition: dead, DeadSubmitted: true}, nil, dead, false},
		{"an unsubmitted seat answers its live disposition", poolSeatState{Disposition: live, DeadDisposition: dead}, nil, live, false},
		{"a failed read is returned", poolSeatState{}, errors.New("beads down"), polecat.WorkstateDisposition{}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			read := func(string, string) (poolSeatState, error) { return tc.state, tc.err }
			got, err := poolReconcileDispositionWith(read)("gastown", "ember")
			if (err != nil) != tc.wantErr || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("disposition = %+v, error = %v; want %+v, error %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

// TestPoolSandboxSeatForSplitsAtTheRigPrefix resolves a sandbox name the way
// session.PolecatSessionName built it, and refuses a name no rig's prefix
// matches rather than inventing a seat.
func TestPoolSandboxSeatForSplitsAtTheRigPrefix(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeTestRigsConfig(t, town, "gastown")
	seatOf := poolSandboxSeatFor(town)
	if seatOf == nil {
		t.Fatal("a town with a rig registry resolved no seat")
	}
	if rig, name, ok := seatOf("ga-ember"); !ok || rig != "gastown" || name != "ember" {
		t.Errorf("seat of ga-ember = %q/%q, %v, want gastown/ember, true", rig, name, ok)
	}
	if rig, name, ok := seatOf("zz-ember"); ok || rig != "" || name != "" {
		t.Errorf("seat of zz-ember = %q/%q, %v, want no seat", rig, name, ok)
	}
}
