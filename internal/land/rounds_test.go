package land

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
)

// ledgerIn is a ledger over a fresh temp dir and a fixed clock.
func ledgerIn(t *testing.T, bead string) *RoundsLedger {
	t.Helper()
	return &RoundsLedger{OutDir: t.TempDir(), Bead: bead, Now: func() time.Time {
		return time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	}}
}

// must fails t on err: a ledger call a test only makes to set up its state.
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// rendered is Render's output as the test reads it: the schema gt-3l5qy hands
// om through --rounds-file.
type rendered []struct {
	Round    int    `json:"round"`
	Head     string `json:"head"`
	Findings []struct {
		ID      string `json:"id"`
		Text    string `json:"text"`
		Outcome string `json:"outcome"`
	} `json:"findings"`
}

// openCounts is how many findings of each round are still open, read from the
// ledger rather than from the file om reads: om's file carries no such count.
func openCounts(t *testing.T, l *RoundsLedger) []int {
	t.Helper()
	doc, err := l.load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	var out []int
	for _, r := range renderRounds(doc.Rounds) {
		out = append(out, r.OpenAtLand)
	}
	return out
}

func renderedOf(t *testing.T, l *RoundsLedger, maxBytes int) rendered {
	t.Helper()
	data, err := l.Render(maxBytes)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	// om refuses a field it does not know (--rounds-file: json: unknown field),
	// so the test decodes the file strictly, as om does.
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var out rendered
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("Render wrote %q, not the rounds om reads (%v)", data, err)
	}
	return out
}

// TestRoundsLedgerRoundTrip: append, settle and render a round through a temp
// dir, and the round comes back with each finding's text and outcome and the
// count still open (gt-yphcl).
func TestRoundsLedgerRoundTrip(t *testing.T) {
	t.Parallel()
	l := ledgerIn(t, "gt-abc")
	findings := []Finding{
		{ID: "F1", Severity: "major", Path: "internal/land/a.go", Line: 3, Title: "not atomic"},
		{ID: "F2", Severity: "minor", Path: "internal/land/b.go", Title: "name"},
	}
	if err := l.Append(1, "head1", findings); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := l.Settle(FindingKey{File: "internal/land/a.go", ID: "F1"}, OutcomeFixed); err != nil {
		t.Fatalf("Settle: %v", err)
	}
	rounds := renderedOf(t, l, 0)
	if len(rounds) != 1 {
		t.Fatalf("Render returned %d round(s), want 1", len(rounds))
	}
	r := rounds[0]
	if r.Round != 1 || r.Head != "head1" {
		t.Errorf("round = %d at head %q, want 1 at head1", r.Round, r.Head)
	}
	if got := openCounts(t, l); len(got) != 1 || got[0] != 1 {
		t.Errorf("open counts = %v, want [1] (F1 is fixed)", got)
	}
	if len(r.Findings) != 2 {
		t.Fatalf("round carries %d finding(s), want 2", len(r.Findings))
	}
	first, second := r.Findings[0], r.Findings[1]
	if first.ID != "F1" || first.Text != "internal/land/a.go: not atomic" || first.Outcome != string(OutcomeFixed) {
		t.Errorf("first finding = %+v, want F1 with the file in front of the text, fixed", first)
	}
	if second.ID != "F2" || second.Outcome != string(OutcomeOpen) {
		t.Errorf("second finding = %+v, want F2 open", second)
	}
	// The file lives where the bead's name says, and the injected clock
	// stamped the round.
	data, err := os.ReadFile(filepath.Join(l.OutDir, "rounds-gt-abc.json"))
	if err != nil {
		t.Fatalf("ledger file: %v", err)
	}
	var doc ledgerDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("ledger file is not JSON: %v", err)
	}
	if len(doc.Rounds) != 1 || !doc.Rounds[0].At.Equal(time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("stored rounds = %+v, want one stamped with the injected clock", doc.Rounds)
	}
}

// TestRoundsLedgerRecordsARoundWithoutFindings: an approval that raised
// nothing is still a round, and om reads an empty array rather than null.
func TestRoundsLedgerRecordsARoundWithoutFindings(t *testing.T) {
	t.Parallel()
	l := ledgerIn(t, "gt-abc")
	if err := l.Append(2, "head2", nil); err != nil {
		t.Fatalf("Append: %v", err)
	}
	rounds := renderedOf(t, l, 0)
	if len(rounds) != 1 || rounds[0].Round != 2 || len(rounds[0].Findings) != 0 {
		t.Errorf("Render = %+v, want round 2 with no findings and nothing open", rounds)
	}
	data, err := l.Render(0)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(string(data), `"findings":[]`) {
		t.Errorf("Render wrote %s, want an empty findings array", data)
	}
}

// TestRoundsLedgerSettleReachesEveryRoundAndReportsAnUnknownFinding: a finding
// an earlier round raised is settled in every round that carries it, and a
// key no round carries is an error rather than a silent no-op.
func TestRoundsLedgerSettleReachesEveryRoundAndReportsAnUnknownFinding(t *testing.T) {
	t.Parallel()
	l := ledgerIn(t, "gt-abc")
	key := FindingKey{File: "a.go", ID: "F1"}
	if err := l.Append(1, "head1", []Finding{{ID: "F1", Path: "a.go", Title: "raised"}}); err != nil {
		t.Fatalf("Append round 1: %v", err)
	}
	if err := l.Append(2, "head2", []Finding{{ID: "F1", Path: "a.go", Title: "raised again"}}); err != nil {
		t.Fatalf("Append round 2: %v", err)
	}
	if err := l.Settle(key, OutcomeAccepted); err != nil {
		t.Fatalf("Settle: %v", err)
	}
	for _, r := range renderedOf(t, l, 0) {
		if got := r.Findings[0].Outcome; got != string(OutcomeAccepted) {
			t.Errorf("round %d records %q, want accepted in every round", r.Round, got)
		}
		if got := openCounts(t, l)[0]; got != 0 {
			t.Errorf("round %d reports %d open, want 0", r.Round, got)
		}
	}
	if err := l.Settle(FindingKey{ID: "F9"}, OutcomeFixed); err == nil {
		t.Error("Settle of a finding no round carries reported no error")
	}
	if err := l.Settle(key, Outcome("ignored")); err == nil {
		t.Error("Settle of an outcome the ledger never writes reported no error")
	}
	if err := l.Settle(FindingKey{File: "a.go"}, OutcomeFixed); err == nil {
		t.Error("Settle of a key without an id reported no error")
	}
}

// TestRoundsLedgerSettleByName: a key naming only the id settles the finding in
// every file that raises it, the way a bare id in a comment does, and a key
// naming a file settles only that file's (gt-yphcl).
func TestRoundsLedgerSettleByName(t *testing.T) {
	t.Parallel()
	l := ledgerIn(t, "gt-abc")
	if err := l.Append(1, "head1", []Finding{
		{ID: "F1", Path: "a.go", Title: "in a"},
		{ID: "F1", Path: "b.go", Title: "in b"},
	}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := l.Settle(FindingKey{File: "b.go", ID: "F1"}, OutcomeRebutted); err != nil {
		t.Fatalf("Settle by file: %v", err)
	}
	byFile := renderedOf(t, l, 0)[0].Findings
	if byFile[0].Outcome != string(OutcomeOpen) || byFile[1].Outcome != string(OutcomeRebutted) {
		t.Errorf("settling b.go's F1 left %q and %q, want open and rebutted", byFile[0].Outcome, byFile[1].Outcome)
	}
	if err := l.Settle(FindingKey{ID: "F1"}, OutcomeFixed); err != nil {
		t.Fatalf("Settle by id: %v", err)
	}
	for _, f := range renderedOf(t, l, 0)[0].Findings {
		if f.Outcome != string(OutcomeFixed) {
			t.Errorf("settling a bare id left %q at %q, want fixed in every file", f.Text, f.Outcome)
		}
	}
}

// TestRoundsLedgerReappendDoesNotSettleIdlessFindings: om findings need not
// have ids, two of them in one file share a key, and neither inherits its
// neighbor's outcome on a re-append (gt-yphcl).
func TestRoundsLedgerReappendDoesNotSettleIdlessFindings(t *testing.T) {
	t.Parallel()
	l := ledgerIn(t, "gt-abc")
	// A ledger that records one id-less finding settled and its neighbor not:
	// the two share a key, so the re-append must settle neither from the other.
	doc := `{"bead":"gt-abc","rounds":[{"round":1,"head":"head1","findings":[` +
		`{"id":"","file":"a.go","text":"first","outcome":"fixed"},` +
		`{"id":"","file":"a.go","text":"second","outcome":"open"}]}]}`
	if err := os.WriteFile(filepath.Join(l.OutDir, "rounds-gt-abc.json"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	idless := []Finding{{Path: "a.go", Title: "first"}, {Path: "a.go", Title: "second"}}
	if err := l.Append(1, "head1", idless); err != nil {
		t.Fatalf("re-append: %v", err)
	}
	// read the ledger, not Render: Render refuses an id-less finding (gt-2rvuze).
	held, err := l.load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	findings := held.Rounds[0].Findings
	if findings[0].Outcome != OutcomeOpen || findings[1].Outcome != OutcomeOpen {
		t.Errorf("re-appended outcomes = %q and %q, want both open: an id-less finding cannot be told from its neighbor",
			findings[0].Outcome, findings[1].Outcome)
	}
}

// TestRoundsLedgerReappendKeepsSettledOutcomes: a retry of the same attempt
// re-appends the round, and the outcomes it recorded survive it; a takeover's
// retry keeps its own lane's outcomes and inherits none from the polecat's
// (gt-yphcl, gt-p28de8).
func TestRoundsLedgerReappendKeepsSettledOutcomes(t *testing.T) {
	t.Parallel()
	both := []Finding{{ID: "F1", Path: "a.go", Title: "raised"}, {ID: "F2", Path: "a.go", Title: "other"}}
	for _, tc := range []struct {
		name, lane string
		f1         Outcome
	}{
		{"polecat retry", "", OutcomeAccepted},
		{"takeover retry inherits none of the polecat's round 1", "crew/overseer", OutcomeOpen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := ledgerIn(t, "gt-abc")
			must(t, l.Append(1, "head1", both))
			must(t, l.Settle(FindingKey{File: "a.go", ID: "F1"}, OutcomeAccepted))
			must(t, l.AppendLane(tc.lane, 1, "head2", both))
			must(t, l.Settle(FindingKey{File: "a.go", ID: "F2"}, OutcomeFixed))
			must(t, l.AppendLane(tc.lane, 1, "head3", both))
			rounds := renderedOf(t, l, 0)
			last := rounds[len(rounds)-1]
			if last.Head != "head3" || last.Findings[0].Outcome != string(tc.f1) || last.Findings[1].Outcome != string(OutcomeFixed) {
				t.Errorf("retried round = %+v, want F1 %q (its own lane's) and F2 fixed", last, tc.f1)
			}
		})
	}
}

// TestRoundsLedgerRenderDropsTheOldestRoundsOverTheCap: an output over the cap
// keeps the newest rounds whole, and the newest round stays even alone over it
// (gt-yphcl).
func TestRoundsLedgerRenderDropsTheOldestRoundsOverTheCap(t *testing.T) {
	t.Parallel()
	l := ledgerIn(t, "gt-abc")
	text := strings.Repeat("x", 300)
	for round := 1; round <= 3; round++ {
		if err := l.Append(round, "head", []Finding{{ID: "F1", Path: "a.go", Title: text}}); err != nil {
			t.Fatalf("Append round %d: %v", round, err)
		}
	}
	if got := len(renderedOf(t, l, 0)); got != 3 {
		t.Errorf("Render at the default cap kept %d round(s), want all 3", got)
	}
	capped := renderedOf(t, l, 500)
	if len(capped) != 1 {
		t.Fatalf("Render at 500 bytes kept %d round(s), want the newest only", len(capped))
	}
	if capped[0].Round != 3 {
		t.Errorf("the kept round is %d, want the newest, 3", capped[0].Round)
	}
	if lone := renderedOf(t, l, 10); len(lone) != 1 || lone[0].Round != 3 {
		t.Errorf("Render under the newest round's own size = %+v, want round 3 kept whole", lone)
	}
	if empty := renderedOf(t, ledgerIn(t, "gt-empty"), 0); len(empty) != 0 {
		t.Errorf("an empty ledger rendered %+v, want no rounds", empty)
	}
}

// TestRoundsLedgerReportsACorruptFile: a ledger file that does not parse, or
// records one round twice, is an error the caller treats as no history, and
// the file is left for a human rather than overwritten (gt-yphcl).
func TestRoundsLedgerReportsACorruptFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "not json", body: "{\"bead\": \"gt-abc\", "},
		{name: "two entries for one round", body: `{"bead":"gt-abc","rounds":[{"round":1},{"round":1}]}`},
		{name: "two entries for one lane and round", body: `{"bead":"gt-abc","rounds":[{"round":1,"lane":"crew/overseer"},{"round":1,"lane":"crew/overseer"}]}`},
		{name: "an outcome the ledger never writes", body: `{"bead":"gt-abc","rounds":[{"round":1,"findings":[{"id":"F1","outcome":"maybe"}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := ledgerIn(t, "gt-abc")
			name := filepath.Join(l.OutDir, "rounds-gt-abc.json")
			if err := os.WriteFile(name, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := l.Render(0); !errors.Is(err, ErrRoundsCorrupt) {
				t.Errorf("Render on a corrupt ledger = %v, want ErrRoundsCorrupt", err)
			}
			if err := l.Append(1, "head", nil); !errors.Is(err, ErrRoundsCorrupt) {
				t.Errorf("Append on a corrupt ledger = %v, want ErrRoundsCorrupt", err)
			}
			if err := l.Settle(FindingKey{ID: "F1"}, OutcomeFixed); !errors.Is(err, ErrRoundsCorrupt) {
				t.Errorf("Settle on a corrupt ledger = %v, want ErrRoundsCorrupt", err)
			}
			after, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != tc.body {
				t.Errorf("the corrupt ledger was rewritten to %q", after)
			}
		})
	}
}

// TestRoundsLedgerKeepsEachLanesRound: a round is keyed by its lane and its
// number, so a takeover's round 1 adds beside the polecat's round 1 (gt-p28de8).
func TestRoundsLedgerKeepsEachLanesRound(t *testing.T) {
	t.Parallel()
	l := ledgerIn(t, "gt-abc")
	finding := []Finding{{ID: "F1", Severity: "major", Path: "a.go", Line: 1, Title: "not atomic"}}
	for i, head := range []string{"p1", "p2", "p3"} {
		must(t, l.Append(i+1, head, finding))
	}
	must(t, l.AppendLane("crew/overseer", 1, "crewhead", finding))
	rounds := renderedOf(t, l, 0)
	if len(rounds) != 4 || rounds[0].Head != "p1" || rounds[1].Head != "p2" || rounds[2].Head != "p3" || rounds[3].Head != "crewhead" || len(rounds[0].Findings) != 1 || rounds[0].Findings[0].ID != "F1" {
		t.Fatalf("rendered rounds = %+v, want four rounds with heads p1, p2, p3, crewhead in order, and p1 carrying F1", rounds)
	}

	// A retry of the same lane and round still replaces its own record.
	must(t, l.AppendLane("crew/overseer", 1, "crewhead2", finding))
	if rounds = renderedOf(t, l, 0); len(rounds) != 4 || rounds[3].Head != "crewhead2" {
		t.Errorf("a retried crew round rendered %+v, want four rounds with crewhead2 at round 1", rounds)
	}

	// A record written before the ledger keyed on lane is the polecat lane: an
	// Append replaces it, and a crew round 1 joins it rather than displacing it.
	old := ledgerIn(t, "gt-def")
	data := []byte(`{"bead":"gt-def","rounds":[{"round":1,"head":"old","at":"2026-10-26T12:00:00Z","findings":[]}]}`)
	must(t, os.WriteFile(filepath.Join(old.OutDir, "rounds-gt-def.json"), data, 0o600))
	must(t, old.Append(1, "new", nil))
	must(t, old.AppendLane("crew/overseer", 1, "crewhead", nil))
	if got := renderedOf(t, old, 0); len(got) != 2 || got[0].Head != "new" {
		t.Errorf("a lane-less round 1 took Append's %+v, want it replaced by \"new\" and joined by the crew's round 1", got)
	}
}

// TestRoundsLedgerOrdersByLane: Render lists each lane's rounds together, lanes
// in first-appearance order, keeping a pre-lane file's order, and over the byte
// cap it drops each lane's earliest round so the newest of every lane survives
// (gt-sp439m).
func TestRoundsLedgerOrdersByLane(t *testing.T) {
	t.Parallel()
	// The four rounds below render as 153 bytes, three as 115, two as 77, one as 39: 50 fits at most two, 120 three.
	grouped := []ledgerRound{{Round: 1, Head: "p1"}, {Round: 2, Head: "p2"}, {Round: 3, Head: "p3"}, {Round: 1, Lane: "crew/overseer", Head: "c1"}}
	cases := []struct {
		name, stored string        // the case, and the ledger file before any append
		add          []ledgerRound // rounds appended through AppendLane after, in call order
		capBytes     int           // Render's byte cap; 0 means the default
		want         string        // heads in Render's order
	}{
		{"polecat rounds 1 to 3, then a crew round 1", `{"bead":"gt-abc","rounds":null}`, grouped, 0, "p1 p2 p3 c1"},
		{"a file that stores one lane's rounds apart", `{"bead":"gt-abc","rounds":[{"round":1,"head":"p1"},{"round":1,"lane":"crew/overseer","head":"c1"},{"round":2,"head":"p2"},{"round":3,"head":"p3"}]}`, nil, 0, "p1 p2 p3 c1"},
		{"a file written before the lane field", `{"bead":"gt-abc","rounds":[{"round":1,"head":"old1"},{"round":2,"head":"old2"},{"round":3,"head":"old3"}]}`, nil, 0, "old1 old2 old3"},
		{"the grouped rounds at a cap that fits only the two lane-newest", `{"bead":"gt-abc","rounds":null}`, grouped, 50, "p3 c1"},
		{"the grouped rounds at a cap that fits three", `{"bead":"gt-abc","rounds":null}`, grouped, 120, "p2 p3 c1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := ledgerIn(t, "gt-abc")
			must(t, os.WriteFile(filepath.Join(l.OutDir, "rounds-gt-abc.json"), []byte(tc.stored), 0o600))
			for _, r := range tc.add {
				must(t, l.AppendLane(r.Lane, r.Round, r.Head, nil))
			}
			first := renderedOf(t, l, tc.capBytes)
			reloaded := renderedOf(t, &RoundsLedger{OutDir: l.OutDir, Bead: l.Bead}, tc.capBytes)
			want := strings.Fields(tc.want)
			if len(first) != len(want) || len(reloaded) != len(want) {
				t.Fatalf("Render listed %d rounds, then %d after a reload, want %d", len(first), len(reloaded), len(want))
			}
			for i := range want {
				if first[i].Head != want[i] || reloaded[i].Head != want[i] {
					t.Fatalf("round %d is %q, then %q after a reload, want %q", i+1, first[i].Head, reloaded[i].Head, want[i])
				}
			}
		})
	}
}

// failingFS is an fs whose write always fails: the seam a test uses to reach
// the save path without a broken host.
type failingFS struct {
	osLedgerFS
	err error
}

func (f failingFS) WriteFile(string, []byte, os.FileMode) error { return f.err }

// TestRoundsLedgerReportsAFailedWrite: a ledger that cannot be written is an
// error the landing logs and survives.
func TestRoundsLedgerReportsAFailedWrite(t *testing.T) {
	t.Parallel()
	boom := errors.New("no space")
	l := ledgerIn(t, "gt-abc")
	l.FS = failingFS{err: boom}
	if err := l.Append(1, "head", nil); !errors.Is(err, boom) {
		t.Errorf("Append over a failing write = %v, want %v", err, boom)
	}
}

// TestFindingOutcome: the mapping from the old outcome, the later round's
// classification and the bead's comments to a finding's outcome (gt-yphcl).
// om's classification decides a finding nobody settled; a comment from the
// allowlist settles it whatever the round said; omission settles nothing.
func TestFindingOutcome(t *testing.T) {
	t.Parallel()
	const at = "2026-10-26T12:00:00Z"
	comments := []beads.Comment{
		{Author: "Test Operator", Text: "ACCEPTED-RISK: F2 the mount is approved by design 5.5", CreatedAt: at},
		{Author: "town/crew/overseer", Text: "REBUTTAL: F3 the guard runs on the write path too", CreatedAt: at},
		{Author: "town/crew/overseer", Text: "ACCEPTED-RISK: internal/land/rounds.go:F4 approved there too", CreatedAt: at},
		{Author: "Test Operator", Text: "ACCEPTED-RISK:F7 approved with no space after the marker", CreatedAt: at},
		{Author: "Test Operator", Text: "ACCEPTED-RISK: internal/land/other.go:F1 approved there", CreatedAt: at},
		{Author: "gastown/polecats/immortan", Text: "ACCEPTED-RISK: F1 my own work is fine", CreatedAt: at},
		{Author: "gastown/polecats/immortan", Text: "REBUTTAL: F6 not my problem", CreatedAt: at},
		{Author: "Test Operator", Text: "ACCEPTED-RISK: F5 approved\nACCEPTED-RISK: F10 approved too\nthe F8 mention here is prose", CreatedAt: at},
	}
	inFile := FindingKey{File: "internal/land/rounds.go", ID: "F1"}
	tests := []struct {
		name  string
		key   FindingKey
		prev  Outcome
		class Classification
		want  Outcome
	}{
		{name: "om classifies it resolved", key: inFile, class: ClassificationResolved, want: OutcomeFixed},
		{name: "om does not mention it", key: inFile, class: ClassificationUnresolved, want: OutcomeOpen},
		{name: "om regresses a fixed finding", key: inFile, prev: OutcomeFixed, class: ClassificationRegressed, want: OutcomeOpen},
		{name: "om does not mention a fixed finding", key: inFile, prev: OutcomeFixed, class: ClassificationUnresolved, want: OutcomeFixed},
		{name: "an accepted risk names it", key: FindingKey{ID: "F2"}, want: OutcomeAccepted},
		{name: "a rebuttal names it", key: FindingKey{ID: "F3"}, want: OutcomeRebutted},
		{name: "a file and id form settles nothing: a comment names an id", key: FindingKey{File: "internal/land/rounds.go", ID: "F4"}, want: OutcomeOpen},
		{name: "one comment with two id lines settles each id", key: FindingKey{ID: "F5"}, want: OutcomeAccepted},
		{name: "the second id line of one comment settles its id", key: FindingKey{ID: "F10"}, want: OutcomeAccepted},
		{name: "a prose mention of an id settles nothing", key: FindingKey{ID: "F8"}, want: OutcomeOpen},
		{name: "an id names one finding exactly: F10 does not settle F1", key: inFile, class: ClassificationUnresolved, want: OutcomeOpen},
		{name: "an accepted risk names a bare id with no space after the marker", key: FindingKey{ID: "F7"}, want: OutcomeAccepted},
		{name: "a file scoped comment does not settle the id in another file", key: inFile, class: ClassificationUnresolved, want: OutcomeOpen},
		{name: "an accepted risk is not reopened by omission", key: FindingKey{ID: "F2"}, prev: OutcomeAccepted, class: ClassificationUnresolved, want: OutcomeAccepted},
		{name: "an unmatched finding stays open", key: FindingKey{ID: "F9"}, class: ClassificationUnresolved, want: OutcomeOpen},
		{name: "a polecat's accepted risk is ignored", key: inFile, class: ClassificationUnresolved, want: OutcomeOpen},
		{name: "a polecat's rebuttal is ignored", key: FindingKey{ID: "F6"}, class: ClassificationUnresolved, want: OutcomeOpen},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := findingOutcome(t, tc.prev, tc.class, comments, tc.key); got != tc.want {
				t.Errorf("FindingOutcome(%q, %q, %s) = %q, want %q", tc.prev, tc.class, tc.key, got, tc.want)
			}
		})
	}
}

// TestLandRoundsLedgerRoundIsTheReviewsLogAttempt: the landing path records
// each round through the same read of the bead the reviews log counts, so a
// round and the attempt it names cannot drift apart (gt-yphcl).
func TestLandRoundsLedgerRoundIsTheReviewsLogAttempt(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	reviews := reviewsFileIn(t)
	l := f.lander()
	l.Reviews = reviews
	l.RoundsDir = t.TempDir()
	f.review.fn = func(string) (Verdict, error) {
		return Verdict{Verdict: VerdictRequestChanges, Score: 0.5, Findings: []Finding{
			{ID: "F1", Severity: "major", Path: "b.txt", Line: 1, Title: "not atomic"}}}, nil
	}
	if _, err := l.Land(context.Background(), f.work); err == nil {
		t.Fatal("the first landing passed; want a review rejection")
	}
	f.requeue(1)
	f.review.fn = func(string) (Verdict, error) {
		return Verdict{Verdict: VerdictRequestChanges, Score: 0.6, Findings: []Finding{
			{ID: "F2", Severity: "major", Path: "b.txt", Line: 2, Title: "still not atomic"}}}, nil
	}
	if _, err := l.Land(context.Background(), f.work); err == nil {
		t.Fatal("the second landing passed; want a review rejection")
	}
	recs, err := reviews.Since(time.Time{})
	if err != nil {
		t.Fatalf("reviews log: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("reviews log holds %d record(s), want 2", len(recs))
	}
	ledger := RoundsLedger{OutDir: l.RoundsDir, Bead: f.work.BeadID}
	rounds := renderedOf(t, &ledger, 0)
	if len(rounds) != len(recs) {
		t.Fatalf("ledger holds %d round(s) for %d review record(s)", len(rounds), len(recs))
	}
	for i, rec := range recs {
		if rounds[i].Round != rec.Attempt {
			t.Errorf("ledger round %d names attempt %d, but reviews record %d is attempt %d", i+1, rounds[i].Round, i+1, rec.Attempt)
		}
		if rounds[i].Head != f.work.Head {
			t.Errorf("round %d records head %q, want the submitted head %q", rounds[i].Round, rounds[i].Head, f.work.Head)
		}
		if got := openCounts(t, &ledger)[i]; got != 1 {
			t.Errorf("round %d reports %d open, want its one unsettled finding", rounds[i].Round, got)
		}
	}
}

// TestLandRoundsLedgerCountsPastTheCeilingTheReviewsLogStopsAt pins the one
// place the two records deliberately diverge (gt-k10bq): a round above
// MaxReworkAttempts is still a round, so the ledger keeps its own count, while
// the reviews log stops at the ceiling so its line matches the MERGE REJECTION
// block the landing writes (gt-ern0y). Clamping either side loses what the
// other reads.
func TestLandRoundsLedgerCountsPastTheCeilingTheReviewsLogStopsAt(t *testing.T) {
	t.Parallel()
	f := barFixture(t, "0.8")
	seedReviewRejections(t, f, MaxReworkAttempts)
	reviews := reviewsFileIn(t)
	l := f.lander()
	l.Reviews = reviews
	l.RoundsDir = t.TempDir()
	f.review.fn = func(string) (Verdict, error) {
		return Verdict{Verdict: VerdictRequestChanges, Score: 0.4, Findings: []Finding{
			{ID: "F4", Severity: "major", Path: "b.txt", Line: 1, Title: "still not atomic"}}}, nil
	}
	_, err := l.Land(context.Background(), f.work)
	var rej *Rejection
	if !errors.As(err, &rej) || rej.Kind != RejectReview || rej.RecordErr != nil {
		t.Fatalf("Land = %T %v, want a recorded review rejection", err, err)
	}
	recs, err := reviews.Since(time.Time{})
	if err != nil || len(recs) != 1 {
		t.Fatalf("reviews log = %+v, %v; want this landing's one line", recs, err)
	}
	if recs[0].Attempt != MaxReworkAttempts {
		t.Errorf("reviews log names attempt %d, want the ceiling %d its block carries", recs[0].Attempt, MaxReworkAttempts)
	}
	rounds := renderedOf(t, &RoundsLedger{OutDir: l.RoundsDir, Bead: f.work.BeadID}, 0)
	if len(rounds) != 1 || rounds[0].Round != MaxReworkAttempts+1 {
		t.Fatalf("ledger rounds = %+v, want the landing's own round %d, unclamped", rounds, MaxReworkAttempts+1)
	}
}

// TestLandSurvivesACorruptRoundsLedger: the ledger is the landing's history,
// not its precondition, so a file that does not parse costs a log line and the
// landing rejects exactly as it did before (gt-yphcl).
func TestLandSurvivesACorruptRoundsLedger(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	l.RoundsDir = t.TempDir()
	l.Reviews = reviewsFileIn(t)
	if err := os.WriteFile(filepath.Join(l.RoundsDir, "rounds-"+f.work.BeadID+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	l.Out = &out
	f.review.fn = func(string) (Verdict, error) {
		return Verdict{Verdict: VerdictRequestChanges, Score: 0.4, Findings: []Finding{
			{ID: "F1", Severity: "major", Path: "b.txt", Line: 1, Title: "broken"}}}, nil
	}
	_, err := l.Land(context.Background(), f.work)
	f.assertRejected(t, err, RejectReview, LabelRework)
	// The unreadable ledger is named once for the bead, when the review reads it
	// (roundsText), and the review runs without rounds.
	if n := strings.Count(out.String(), "could not read the rounds ledger"); n != 1 {
		t.Errorf("the unreadable ledger is named %d time(s) in the landing log, want once:\n%s", n, out.String())
	}
}

// An unreadable rounds ledger is named once for its bead, not on every round:
// the review runs without rounds and the log says so once (gt-yphcl).
func TestLogRoundsNamesAnUnreadableLedgerOncePerBead(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "landing-gt-yphcl")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rounds-gt-yphcl.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	l := &Lander{RoundsDir: dir, Out: &out}
	issue := &beads.Issue{ID: "gt-yphcl"}
	w := Work{BeadID: "gt-yphcl", Head: "abc123"}
	v := Verdict{Verdict: VerdictRequestChanges}
	for i := 0; i < 3; i++ {
		l.logRounds(issue, w, nil, v)
	}
	if n := strings.Count(out.String(), "could not record the round"); n != 1 {
		t.Errorf("the unreadable ledger was named %d times, want once:\n%s", n, out.String())
	}
	if !l.firstRoundsWarning("other-bead") {
		t.Error("a different bead is not named yet, but its warning was suppressed")
	}
}

// TestPriorOutcomes: a finding settles to what om's classification and comments say.
func TestPriorOutcomes(t *testing.T) {
	t.Parallel()
	key := FindingKey{File: "b.txt", ID: "F1"}
	round := func(out Outcome) []ledgerRound {
		return []ledgerRound{{Round: 1, Findings: []ledgerFinding{{ID: "F1", File: "b.txt", Outcome: out}}}}
	}
	const overseer, seat = "town/crew/overseer", "gastown/polecats/emerald"
	none := map[FindingKey]Outcome{}
	for _, tc := range []struct {
		name     string
		rounds   []ledgerRound
		pc       *PriorClassification
		comments []beads.Comment
		want     map[FindingKey]Outcome
	}{
		{"resolved becomes fixed", round(OutcomeOpen), &PriorClassification{Resolved: []string{"F1"}}, nil, map[FindingKey]Outcome{key: OutcomeFixed}},
		{"in no list is not in the map", round(OutcomeOpen), &PriorClassification{}, nil, none},
		{"unresolved is not in the map", round(OutcomeOpen), &PriorClassification{Unresolved: []string{"F1"}}, nil, none},
		{"regressed and fixed becomes open", round(OutcomeFixed), &PriorClassification{Regressed: []string{"F1"}}, nil, map[FindingKey]Outcome{key: OutcomeOpen}},
		{"resolved and regressed stays open", round(OutcomeOpen), &PriorClassification{Resolved: []string{"F1"}, Regressed: []string{"F1"}}, nil, none},
		{"overseer accepted risk accepts", round(OutcomeOpen), &PriorClassification{Unresolved: []string{"F1"}}, []beads.Comment{{Author: overseer, Text: "ACCEPTED-RISK: F1 accepted"}}, map[FindingKey]Outcome{key: OutcomeAccepted}},
		{"overseer rebuttal rebuts", round(OutcomeOpen), &PriorClassification{Unresolved: []string{"F1"}}, []beads.Comment{{Author: overseer, Text: "REBUTTAL: F1 is wrong"}}, map[FindingKey]Outcome{key: OutcomeRebutted}},
		{"seat rebuttal settles nothing", round(OutcomeOpen), &PriorClassification{Unresolved: []string{"F1"}}, []beads.Comment{{Author: seat, Text: "REBUTTAL: F1"}}, none},
		{"no classification and no comments settle nothing", round(OutcomeOpen), nil, nil, none},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := priorOutcomes(tc.rounds, tc.pc, tc.comments, testOperatorConfig(t)); !maps.Equal(got, tc.want) {
				t.Errorf("priorOutcomes = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestLogRoundsSettlesResolvedFindings: once the next round is recorded, a
// finding om resolved reads fixed in the round that raised it.
func TestLogRoundsSettlesResolvedFindings(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "landing")
	ledger := RoundsLedger{OutDir: dir, Bead: "gt-x"}
	must(t, ledger.Append(1, "p1", []Finding{{ID: "F1", Path: "b.txt", Severity: "major", Title: "broken"}}))
	l := &Lander{RoundsDir: dir, Out: io.Discard}
	// One polecat refusal in the lane makes this landing's round 2.
	issue := &beads.Issue{ID: "gt-x", Notes: laneBlocks("polecat/furiosa/gt-x+nonce", 1, RejectReview)}
	l.logRounds(issue, Work{BeadID: "gt-x", Branch: "polecat/nux/gt-x+nonce", Head: "p2"}, nil,
		Verdict{Verdict: VerdictApprove, PriorFindings: &PriorClassification{Resolved: []string{"F1"}}})
	rounds := renderedOf(t, &RoundsLedger{OutDir: dir, Bead: "gt-x"}, 0)
	if len(rounds) != 2 || len(rounds[0].Findings) != 1 || rounds[0].Findings[0].Outcome != string(OutcomeFixed) {
		t.Fatalf("rounds = %+v, want round 1's F1 fixed beside round 2", rounds)
	}
	// An unreadable ledger makes settlePriors fail rather than settle nothing silently.
	if err := os.WriteFile(filepath.Join(dir, "rounds-gt-x.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ledger.settlePriors(&PriorClassification{Resolved: []string{"F1"}}, nil, nil); err == nil {
		t.Error("settlePriors over an unreadable ledger = nil, want the read error")
	}
}

// TestSettlePriorsWritesOnlyTheKeysItChanged: settlePriors writes a finding by
// its exact (file, id) key, so a fileless key does not reach a same-id finding
// in a file, and a key the map leaves out is not written: round 1's b.txt F1
// stays open.
func TestSettlePriorsWritesOnlyTheKeysItChanged(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const stored = `{"bead":"gt-x","rounds":[` +
		`{"round":1,"head":"p1","at":"2026-10-26T12:00:00Z","findings":[` +
		`{"id":"F1","file":"b.txt","text":"broken","outcome":"open"}]},` +
		`{"round":2,"head":"p2","at":"2026-10-26T12:00:00Z","findings":[` +
		`{"id":"F1","file":"b.txt","text":"still broken","outcome":"accepted"},` +
		`{"id":"F1","text":"no file named","outcome":"open"}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "rounds-gt-x.json"), []byte(stored), 0o600); err != nil {
		t.Fatal(err)
	}
	ledger := RoundsLedger{OutDir: dir, Bead: "gt-x"}
	comments := []beads.Comment{{Author: "town/crew/overseer", Text: "ACCEPTED-RISK: F1 accepted"}}
	if err := ledger.settlePriors(nil, comments, testOperatorConfig(t)); err != nil {
		t.Fatalf("settlePriors: %v", err)
	}
	doc, err := ledger.load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(doc.Rounds) != 2 || len(doc.Rounds[0].Findings) != 1 || len(doc.Rounds[1].Findings) != 2 {
		t.Fatalf("rounds = %+v, want round 1's b.txt F1 and round 2's b.txt and fileless F1", doc.Rounds)
	}
	if got := doc.Rounds[0].Findings[0].Outcome; got != OutcomeOpen {
		t.Errorf("round 1 b.txt F1 = %q, want open: the fileless key must not settle it", got)
	}
	if got := doc.Rounds[1].Findings[0].Outcome; got != OutcomeAccepted {
		t.Errorf("round 2 b.txt F1 = %q, want accepted", got)
	}
	if got := doc.Rounds[1].Findings[1].Outcome; got != OutcomeAccepted {
		t.Errorf("round 2 fileless F1 = %q, want accepted", got)
	}
}

// settleRefusingFS writes everything except a ledger carrying a fixed outcome:
// the seam a test uses to reach the settle save failure without a broken host.
type settleRefusingFS struct {
	osLedgerFS
}

func (f settleRefusingFS) WriteFile(name string, data []byte, perm os.FileMode) error {
	if strings.Contains(string(data), `"outcome":"fixed"`) {
		return errors.New("settle write refused")
	}
	return f.osLedgerFS.WriteFile(name, data, perm)
}

// TestLogRoundsLogsARefusedSettle: a settle that cannot be saved is logged with
// the bead id, the round is still recorded, and the earlier outcome stands.
func TestLogRoundsLogsARefusedSettle(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "landing")
	ledger := RoundsLedger{OutDir: dir, Bead: "gt-x"}
	must(t, ledger.Append(1, "p1", []Finding{{ID: "F1", Path: "b.txt", Severity: "major", Title: "broken"}}))
	var out strings.Builder
	l := &Lander{RoundsDir: dir, RoundsFS: settleRefusingFS{}, Out: &out}
	issue := &beads.Issue{ID: "gt-x", Notes: laneBlocks("polecat/furiosa/gt-x+nonce", 1, RejectReview)}
	l.logRounds(issue, Work{BeadID: "gt-x", Branch: "polecat/nux/gt-x+nonce", Head: "p2"}, nil,
		Verdict{Verdict: VerdictApprove, PriorFindings: &PriorClassification{Resolved: []string{"F1"}}})
	found := false
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.Contains(line, "could not settle") && strings.Contains(line, "gt-x") {
			found = true
		}
	}
	if !found {
		t.Errorf("log = %q, want a line naming gt-x and could not settle", out.String())
	}
	rounds := renderedOf(t, &RoundsLedger{OutDir: dir, Bead: "gt-x"}, 0)
	if len(rounds) != 2 || rounds[1].Round != 2 || len(rounds[0].Findings) != 1 {
		t.Fatalf("rounds = %+v, want round 2 recorded beside round 1", rounds)
	}
	if got := rounds[0].Findings[0].Outcome; got != string(OutcomeOpen) {
		t.Errorf("round 1 F1 = %q, want open: the refused settle wrote nothing", got)
	}
}

// TestLogRoundsKeepsARaisedFindingOpen: a finding the verdict raises again is
// not resolved, so it stays open in both rounds.
func TestLogRoundsKeepsARaisedFindingOpen(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "landing")
	ledger := RoundsLedger{OutDir: dir, Bead: "gt-x"}
	must(t, ledger.Append(1, "p1", []Finding{{ID: "F1", Path: "b.txt", Severity: "major", Title: "broken"}}))
	l := &Lander{RoundsDir: dir, Out: io.Discard}
	issue := &beads.Issue{ID: "gt-x", Notes: laneBlocks("polecat/furiosa/gt-x+nonce", 1, RejectReview)}
	l.logRounds(issue, Work{BeadID: "gt-x", Branch: "polecat/nux/gt-x+nonce", Head: "p2"}, nil,
		Verdict{Verdict: VerdictRequestChanges,
			Findings:      []Finding{{ID: "F1", Path: "b.txt", Severity: "major", Title: "still broken"}},
			PriorFindings: &PriorClassification{Resolved: []string{"F1"}}})
	rounds := renderedOf(t, &RoundsLedger{OutDir: dir, Bead: "gt-x"}, 0)
	if len(rounds) != 2 {
		t.Fatalf("rounds = %+v, want 2", rounds)
	}
	for i, r := range rounds {
		if len(r.Findings) != 1 || r.Findings[0].Outcome != string(OutcomeOpen) {
			t.Errorf("round %d findings = %+v, want its F1 open", i+1, r.Findings)
		}
	}
	if got := withoutRaised(nil, nil); got != nil {
		t.Errorf("withoutRaised(nil, nil) = %+v, want nil", got)
	}
}

// TestSettledFindingByDecision: only the overseer or the operator settles a
// finding id, for both markers; a seat's answer or another id settles nothing
// (gt-bj73dv).
func TestSettledFindingByDecision(t *testing.T) {
	t.Parallel()
	op := &config.OperatorConfig{Names: []string{"Test Operator"}}
	const overseer = "town/crew/overseer"
	cases := []struct {
		name     string
		comments []beads.Comment
		id       string
		want     bool
	}{
		{"the overseer rebuts the id", []beads.Comment{{Author: overseer, Text: "REBUTTAL: f-1 — the lock is held"}}, "f-1", true},
		{"the operator rebuts the id", []beads.Comment{{Author: "Test Operator", Text: "REBUTTAL: f-1"}}, "f-1", true},
		{"the overseer accepts the risk", []beads.Comment{{Author: overseer, Text: "ACCEPTED-RISK: f-1 accepted"}}, "f-1", true},
		{"the operator accepts the risk", []beads.Comment{{Author: "Test Operator", Text: "ACCEPTED-RISK:f-1"}}, "f-1", true},
		{"a seat's rebuttal does not count", []beads.Comment{{Author: "gastown/polecats/emerald", Text: "REBUTTAL: f-1"}}, "f-1", false},
		{"a non-allowlisted accepted risk does not count", []beads.Comment{{Author: "gastown/polecats/emerald", Text: "ACCEPTED-RISK: f-1"}}, "f-1", false},
		{"another id is not this one", []beads.Comment{{Author: overseer, Text: "REBUTTAL: f-10"}}, "f-1", false},
		{"no id is never settled", []beads.Comment{{Author: overseer, Text: "REBUTTAL: f-1"}}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := FindingSettledByDecision(tc.comments, tc.id, op); got != tc.want {
				t.Fatalf("FindingSettledByDecision(%q) = %v, want %v", tc.id, got, tc.want)
			}
		})
	}
}
