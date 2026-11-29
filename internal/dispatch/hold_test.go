package dispatch

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOperatorHold_NoHoldFile_AllowsDispatch(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	if reason := OperatorHold(townRoot); reason != "" {
		t.Fatalf("OperatorHold on a town with no hold = %q, want \"\"", reason)
	}
}

func TestOperatorHold_HoldFilePresent_RefusesAndNamesTheFile(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	path := filepath.Join(townRoot, "seat-refill.hold")
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatalf("write hold: %v", err)
	}
	reason := OperatorHold(townRoot)
	if reason == "" {
		t.Fatal("OperatorHold ignored the operator hold file")
	}
	if !strings.Contains(reason, path) {
		t.Errorf("reason %q does not name the hold file %s, so an operator cannot tell what to remove", reason, path)
	}
}

// An empty file is enough: the operator's gesture is `touch`, and the shell
// plugin tests only existence.
func TestOperatorHold_HoldDirectoryAlsoCounts(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	if err := os.Mkdir(filepath.Join(townRoot, "seat-refill.hold"), 0755); err != nil {
		t.Fatalf("mkdir hold: %v", err)
	}
	if OperatorHold(townRoot) == "" {
		t.Fatal("a hold path that exists as a directory must still hold, as `[ -e ]` does in run.sh")
	}
}

func TestOperatorHold_TownEstop_Refuses(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(townRoot, "ESTOP"), []byte("manual\t2026-09-24T00:00:00Z\ttest\n"), 0644); err != nil {
		t.Fatalf("write ESTOP: %v", err)
	}
	reason := OperatorHold(townRoot)
	if !strings.Contains(reason, "ESTOP") {
		t.Fatalf("OperatorHold under a town ESTOP = %q, want a reason naming ESTOP", reason)
	}
}

// A hold path that cannot be stat'ed for a reason other than not existing is
// a hold that cannot be ruled out; the hand brake fails closed rather than
// letting an automatic dispatcher through. A town root that is a regular file
// makes the stat fail with ENOTDIR, which is not "does not exist".
func TestOperatorHold_UnstatableHoldPath_FailsClosed(t *testing.T) {
	t.Parallel()
	townRoot := filepath.Join(t.TempDir(), "town")
	if err := os.WriteFile(townRoot, nil, 0644); err != nil {
		t.Fatalf("write town file: %v", err)
	}
	if reason := OperatorHold(townRoot); !strings.Contains(reason, "unreadable") {
		t.Fatalf("OperatorHold could not stat the hold path and returned %q, want an unreadable-hold refusal", reason)
	}
}

func TestOperatorHold_EmptyTownRoot_AllowsDispatch(t *testing.T) {
	t.Parallel()
	if reason := OperatorHold(""); reason != "" {
		t.Fatalf("OperatorHold(\"\") = %q; with no town there is no hold to read", reason)
	}
}

func TestRigHold_RigEstopHoldsOnlyThatRig(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(townRoot, "ESTOP.gastown"), []byte("manual\t2026-09-24T00:00:00Z\tt\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if reason := RigHold(townRoot, "gastown"); !strings.Contains(reason, "ESTOP.gastown") {
		t.Errorf("RigHold(gastown) = %q, want a reason naming ESTOP.gastown", reason)
	}
	if reason := RigHold(townRoot, "om"); reason != "" {
		t.Errorf("RigHold(om) = %q; another rig's ESTOP must not hold it", reason)
	}
	if reason := RigHold(townRoot, ""); reason != "" {
		t.Errorf("RigHold with no rig = %q, want the town answer (none)", reason)
	}
}

// An ESTOP sentinel whose presence cannot be determined holds dispatch, as
// the supervisor's e-stop check refuses (gt-e7lqk: the old stat failed open).
// A town root that is a regular file makes the stat ENOTDIR, which is not
// "does not exist". estopHold is checked directly because the hold file's own
// stat fails first through RigHold.
func TestEstopHold_UnstatableEstop_FailsClosed(t *testing.T) {
	t.Parallel()
	townRoot := filepath.Join(t.TempDir(), "town")
	if err := os.WriteFile(townRoot, nil, 0644); err != nil {
		t.Fatal(err)
	}
	for _, rig := range []string{"", "gastown"} {
		if reason := estopHold(townRoot, rig); !strings.Contains(reason, "ESTOP unreadable") {
			t.Errorf("estopHold(%q) with an unstatable ESTOP = %q, want an unreadable-ESTOP hold", rig, reason)
		}
	}
	if reason := RigHold(townRoot, "gastown"); !strings.Contains(reason, "treating as held") {
		t.Errorf("RigHold on an unstatable town = %q, want a fail-closed hold", reason)
	}
}

func TestRigHold_TownHoldHoldsEveryRig(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(townRoot, HoldFileName), nil, 0644); err != nil {
		t.Fatal(err)
	}
	if RigHold(townRoot, "om") == "" {
		t.Error("the town hold must hold every rig")
	}
}

func TestHoldLatch_ReportsOnlyTransitions(t *testing.T) {
	t.Parallel()
	var l HoldLatch
	steps := []struct {
		reason string
		want   bool
	}{
		{"", false},      // never held: nothing to say
		{"held A", true}, // hold appears
		{"held A", false},
		{"held A", false},
		{"held B", true}, // reason changed
		{"", true},       // hold lifted
		{"", false},
	}
	for i, s := range steps {
		if got := l.Changed(s.reason); got != s.want {
			t.Errorf("step %d Changed(%q) = %v, want %v", i, s.reason, got, s.want)
		}
	}
}

// writeRigs writes a registry with each named rig, the held ones carrying
// the dispatch-hold record an operator writes with gt rig hold (gt-vty1v).
func writeRigs(t *testing.T, townRoot string, held, unheld []string) {
	t.Helper()
	entry := func(name string, hold bool) string {
		if !hold {
			return `"` + name + `": {}`
		}
		return `"` + name + `": {"dispatch_hold": {"since": "2026-10-25T12:00:00Z", "by": "ada", "reason": "drain the landing backlog"}}`
	}
	var entries []string
	for _, name := range held {
		entries = append(entries, entry(name, true))
	}
	for _, name := range unheld {
		entries = append(entries, entry(name, false))
	}
	body := `{"version": 1, "rigs": {` + strings.Join(entries, ", ") + `}}`
	if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "rigs.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A rig held out of new dispatches is held with a reason naming the release
// command, while an unheld rig beside it dispatches (gt-vty1v).
func TestRigHold_DispatchHoldHoldsOnlyThatRig(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeRigs(t, townRoot, []string{"gastown"}, []string{"om"})

	reason := RigHold(townRoot, "gastown")
	if !strings.Contains(reason, "drain the landing backlog") || !strings.Contains(reason, "gt rig release gastown") {
		t.Errorf("RigHold(gastown) = %q, want the hold's reason and release command", reason)
	}
	if reason := RigHold(townRoot, "om"); reason != "" {
		t.Errorf("RigHold(om) = %q; another rig's dispatch hold must not hold it", reason)
	}
}

// The town-wide hold file wins over a rig's dispatch hold: it stops every rig,
// so its reason is the one the dispatcher reports (gt-vty1v).
func TestRigHold_TownHoldWinsOverDispatchHold(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeRigs(t, townRoot, []string{"gastown"}, nil)
	if err := os.WriteFile(filepath.Join(townRoot, HoldFileName), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if reason := RigHold(townRoot, "gastown"); !strings.Contains(reason, "operator dispatch hold present") {
		t.Errorf("RigHold(gastown) = %q, want the town-wide hold named first", reason)
	}
}

// A registry that does not load cannot rule a rig's dispatch hold out, so the
// rig reads as held, as a park does when the town config is unreadable.
func TestRigHold_UnreadableRegistryHolds(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "rigs.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if reason := RigHold(townRoot, "gastown"); !strings.Contains(reason, "treating as held") {
		t.Errorf("RigHold on a broken registry = %q, want a fail-closed hold", reason)
	}
}

// TestRigHold_RigRedHold: a reason whose Rig is set holds that rig through
// RigHold and through RigHoldIgnoring with the operator hold file ignored,
// while another rig and the empty rig stay open. A rig ESTOP is answered
// before the red hold, and an unreadable record holds fail closed (gt-kk2n8r).
//
// The assertions for the rig's reason run with no operator hold file: that
// town-wide source answers before the rig checks, so its presence would hide
// the rig's reason.
func TestRigHold_RigRedHold(t *testing.T) {
	t.Parallel()
	rigReason := RedHoldRecord{Reasons: []RedHoldReason{{
		Kind:  RedHoldSweepRed,
		Rig:   "devops",
		Since: time.Date(2026, 11, 20, 10, 30, 0, 0, time.UTC),
	}}}

	t.Run("the rig's own reason holds only that rig", func(t *testing.T) {
		t.Parallel()
		townRoot := t.TempDir()
		writeRedHold(t, townRoot, rigReason)
		if reason := RigHold(townRoot, "devops"); !strings.Contains(reason, "red hold (devops): sweep-red") {
			t.Errorf("RigHold(devops) = %q, want the rig's red hold", reason)
		}
		if reason := RigHold(townRoot, "gastown"); reason != "" {
			t.Errorf("RigHold(gastown) = %q; another rig's red hold must not hold it", reason)
		}
		if reason := RigHold(townRoot, ""); reason != "" {
			t.Errorf("RigHold with no rig = %q; a rig-scoped reason never holds the town", reason)
		}
	})

	t.Run("ignoring the operator hold file still stops at the rig's reason", func(t *testing.T) {
		t.Parallel()
		townRoot := t.TempDir()
		writeRedHold(t, townRoot, rigReason)
		if err := os.WriteFile(filepath.Join(townRoot, HoldFileName), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if reason := RigHold(townRoot, "devops"); !strings.Contains(reason, "operator dispatch hold present") {
			t.Fatalf("RigHold(devops) = %q; the operator hold file answers first in this state", reason)
		}
		if reason := RigHoldIgnoring(townRoot, "devops", OperatorHoldSource); !strings.Contains(reason, "red hold (devops): sweep-red") {
			t.Errorf("RigHoldIgnoring(devops) ignoring the operator hold = %q, want the rig's red hold", reason)
		}
	})

	t.Run("a rig ESTOP is answered before the red hold", func(t *testing.T) {
		t.Parallel()
		townRoot := t.TempDir()
		writeRedHold(t, townRoot, rigReason)
		if err := os.WriteFile(filepath.Join(townRoot, "ESTOP.devops"), []byte("manual\t2026-11-20T10:00:00Z\tt\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if reason := RigHold(townRoot, "devops"); !strings.Contains(reason, "ESTOP.devops") {
			t.Errorf("RigHold(devops) = %q, want the rig ESTOP named before the red hold", reason)
		}
	})

	// holdView's town-wide "red hold" source parses the same file and answers
	// before the rig checks, so the plain RigHold assertion alone cannot reach
	// RigRedHold's fail-closed branch. The second assertion ignores that source
	// to show the branch itself holds.
	t.Run("an unreadable record holds fail closed", func(t *testing.T) {
		t.Parallel()
		townRoot := t.TempDir()
		writeRedHoldRaw(t, townRoot, "{not json")
		if reason := RigHold(townRoot, "devops"); !strings.Contains(reason, "red hold unreadable") || !strings.Contains(reason, "treating as held") {
			t.Errorf("RigHold on an unreadable red hold = %q, want the fail-closed wording", reason)
		}
		if reason := RigHoldIgnoring(townRoot, "devops", "red hold"); !strings.Contains(reason, "red hold unreadable") {
			t.Errorf("RigHoldIgnoring(devops) ignoring the town red hold = %q, want RigRedHold's fail-closed answer", reason)
		}
	})
}

// TestRedHold_RigReasonsOnly: a record of only rig reasons leaves the town
// open, in RedHold and OperatorHold alike; a mixed record holds it and names
// the town kinds only, with the oldest town Since; no reasons still holds.
func TestRedHold_RigReasonsOnly(t *testing.T) {
	t.Parallel()
	// The Rig values are the shape gt-li99ic writes: it is the switch-on that
	// sets Rig on a non-gastown sweep reason, so this reader is tested ahead of
	// its producer and the town is unchanged until that lands (gt-kk2n8r).
	townSince := time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)
	older := townSince.Add(-time.Hour)
	tests := []struct {
		name    string
		reasons []RedHoldReason
		raw     string // written verbatim instead, to present an empty reasons list
		want    string // "" is open; "unreadable" is the fail-closed wording
	}{
		{"rig reasons only", []RedHoldReason{{Kind: RedHoldSweepRed, Rig: "devops", Since: older}}, "", ""},
		{"mixed", []RedHoldReason{
			{Kind: RedHoldSweepRed, Rig: "devops", Since: older}, // older; must not set the town Since
			{Kind: RedHoldMainRed, Since: townSince},
		}, "", "red hold: main-red since 2026-11-20T09:30:00Z"},
		{"no reasons holds", nil, `{"reasons":[]}`, "unreadable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			if tt.raw != "" {
				writeRedHoldRaw(t, townRoot, tt.raw)
			} else {
				writeRedHold(t, townRoot, RedHoldRecord{Reasons: tt.reasons})
			}
			reason := RedHold(townRoot)
			if got := operatorHold(townRoot, testKey, time.Now()); got != reason {
				t.Fatalf("operatorHold = %q, want RedHold's %q", got, reason)
			}
			switch tt.want {
			case "":
				if reason != "" {
					t.Fatalf("RedHold = %q, want the town open", reason)
				}
			case "unreadable":
				if !strings.Contains(reason, "red hold unreadable") {
					t.Fatalf("RedHold = %q, want the fail-closed wording", reason)
				}
			default:
				if !strings.HasPrefix(reason, tt.want) || strings.Contains(reason, "devops") || !strings.Contains(reason, RedHoldPath(townRoot)) {
					t.Fatalf("RedHold = %q, want prefix %q, no rig name and the path", reason, tt.want)
				}
			}
		})
	}
}

// TestHoldView_RigRedHold: the view lists a rig a red hold names as "rig red
// hold <rig>", once per rig in sorted order, and says not clear without
// holding the town. A failed rig listing keeps them listed; no red hold file
// adds none (gt-hghgda).
func TestHoldView_RigRedHold(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 11, 20, 10, 30, 0, 0, time.UTC)
	record := RedHoldRecord{Reasons: []RedHoldReason{
		{Kind: RedHoldSweepRed, Rig: "om", Since: since},
		{Kind: RedHoldSweepRed, Rig: "devops", Since: since},
		{Kind: RedHoldSweepNoResult, Rig: "om", Since: since.Add(time.Hour)},
	}}
	want := []string{"rig red hold devops", "rig red hold om"}
	tests := []struct {
		name   string
		lister rigLister
		parts  []string // strings the Summary must carry
	}{
		{"two rigs are listed in order", listRigESTOPs,
			[]string{"not clear:", "red hold (devops)", "red hold (om)", "the town itself is not held"}},
		{"a failed rig listing keeps them", func(string) ([]string, error) { return nil, errors.New("denied") },
			[]string{"denied", "red hold (devops)", "red hold (om)"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			writeRedHold(t, townRoot, record)
			state := holdView(townRoot, testKey, time.Now(), tt.lister)
			var names []string
			for _, source := range state.Rigs {
				names = append(names, source.Name)
			}
			if !slices.Equal(names, want) {
				t.Fatalf("rig holds = %q, want %q", names, want)
			}
			if reason := state.Held(); reason != "" {
				t.Errorf("Held() = %q, want \"\": a rig red hold holds its rig only", reason)
			}
			summary := state.Summary()
			for _, part := range tt.parts {
				if !strings.Contains(summary, part) {
					t.Errorf("summary = %q, want %q", summary, part)
				}
			}
		})
	}
	if state := viewOf(t.TempDir(), time.Now()); len(state.Rigs) != 0 || state.Summary() != "clear" {
		t.Errorf("view with no red hold file = %+v, summary %q; want no rig holds and clear", state.Rigs, state.Summary())
	}
}
