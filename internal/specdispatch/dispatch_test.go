package specdispatch

import (
	"errors"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dispatch"
)

func TestEligible(t *testing.T) {
	t.Parallel()
	cases := []struct {
		edit func(*Spec)
		ok   bool
		why  string
	}{
		{func(s *Spec) {}, true, ""},
		// The label spec and type feature are retired: neither admits or keeps
		// out a candidate (gt-mmsr2). The type whitelist is what admits the
		// feature bead, not the retired label.
		{func(s *Spec) { s.Labels = nil }, true, ""},
		{func(s *Spec) { s.Type = "feature" }, true, ""},
		{func(s *Spec) { s.Type = "bug" }, true, ""},
		{func(s *Spec) { s.Type = "Feature" }, true, ""},
		{func(s *Spec) { s.Status = "in_progress" }, false, "status in_progress"},
		{func(s *Spec) { s.Status = "deferred" }, false, "deferred"},
		{func(s *Spec) { s.Assignee = "gastown/polecats/ruby" }, false, "assigned"},
		{func(s *Spec) { s.Type = "epic" }, false, "not a work bead: type epic"},
		{func(s *Spec) { s.Type = "wisp" }, false, "not a work bead: type wisp"},
		{func(s *Spec) { s.Type = "molecule"; s.Ephemeral = true }, false, "not a work bead: wisp"},
		{func(s *Spec) { s.Type = "chore" }, false, "type chore"},
		{func(s *Spec) { s.Type = "docs" }, false, "type docs"},
		{func(s *Spec) { s.Labels = []string{"gt:agent"} }, false, "not a work bead: label gt:agent"},
		{func(s *Spec) { s.Labels = append(s.Labels, "gt:ready-to-land") }, false, "label gt:ready-to-land"},
		// A bead mid-submission wears the READY TO LAND block before it wears
		// the label gt done writes second, so the block is the signal that
		// survives a read the label write outran (gt-kr5xv). The field is the
		// bead's own record: no label, no assignee, and still no candidate.
		{func(s *Spec) { s.SubmittedForLanding = true }, false, "submitted for landing (live READY TO LAND block in the notes)"},
		{func(s *Spec) { s.Labels = append(s.Labels, "needs-human") }, false, "label needs-human"},
		// The hand-applied crew-only label: a person lands those beads,
		// so no seat takes one (gt-k1g3e). The label is read before the ceiling,
		// so the refusal names the label even for a P3.
		{func(s *Spec) { s.Labels = append(s.Labels, CrewOnlyLabel) }, false, "label crew-only"},
		{func(s *Spec) { s.Labels = append(s.Labels, "Crew-Only"); s.Priority = 3 }, false, "label crew-only"},
		// crew-only's sibling, and the label a landing rejection leaves in
		// place: the bead's branch comes from a person, so the bead is not a
		// seat's to take (gt-me800). rework beside it does not readmit the
		// bead — that label alone is ordinary work back to a polecat, while
		// this one is a hold the dispatcher names even for a P3 (the crew-only
		// cases above).
		{func(s *Spec) { s.Labels = append(s.Labels, dispatch.HumanOnlyLabel) }, false, "label human-only"},
		{func(s *Spec) {
			s.Labels = append(s.Labels, "Human-Only", "rework")
			s.Priority = 3
		}, false, "label human-only"},
		// The reviewer label was retired with the role (gt-rwp7z.11): a bead
		// still carrying it is held by nothing, so it dispatches as ordinary
		// ready work.
		{func(s *Spec) { s.Labels = append(s.Labels, "Needs-Mayor-Review") }, true, ""},
		// The shared hold rule (dispatch.DispatchHoldFields). gt:needs-human is
		// the spelling internal/land writes and the one excludedLabels never
		// carried, so the bare "needs-human" case above does not cover it
		// (gt-lxxo4).
		{func(s *Spec) { s.Labels = append(s.Labels, "gt:needs-human") }, false, "label gt:needs-human"},
		// needs-pro was the retired pro seat's selector. With no reserved seat
		// left, the shared rule's hold on it stands (gt-lxxo4).
		{func(s *Spec) { s.Labels = append(s.Labels, "needs-pro") }, false, "label needs-pro"},
		// The operator's mark on a bead nobody is assigned: the sling guard
		// refuses it late; the dispatcher must skip it here (gt-21pl0).
		{func(s *Spec) { s.Labels = append(s.Labels, "operator") }, false, "label operator"},
		{func(s *Spec) {
			s.Labels = append(s.Labels, "operator", "needs-pro")
		}, false, "label operator"},
		// A ruling in prose is a hold wherever it is written (gt-tq6l). The
		// marker has to begin the line, decoration aside. The ruling the
		// retired role wrote names its author, not a marker the dispatcher
		// still reads, so that spelling no longer holds a bead (gt-rwp7z.11).
		{func(s *Spec) { s.Design = "Some context.\n\n- do not redispatch: park it." }, false, "do not redispatch in design"},
		{func(s *Spec) { s.Design = "## MAYOR DESIGN DECISION: park it." }, true, ""},
		{func(s *Spec) { s.Notes = "- do not redispatch" }, false, "do not redispatch in notes"},
		// A note that only quotes the wording back is not a ruling, and an
		// unassigned bead with no marker stays the dispatcher's (the control
		// case is the empty edit at the top of the table).
		{func(s *Spec) { s.Notes = "this note explains the do-not-redispatch marker" }, true, ""},
		{func(s *Spec) { s.Priority = 2 }, true, ""},
		// A parent whose children are open is the container rule's skip, not
		// the split rule's: the label is the split's own record, so a bead with
		// children and no label is the candidate it was (hq-et8bc).
		{func(s *Spec) { s.Children = []Child{{ID: "gt-slice", Status: "open"}} }, true, ""},
		{func(s *Spec) { s.Priority = 3 }, false, "priority P3 outside the ceiling P2"},
		{func(s *Spec) { s.Priority = -1 }, false, "priority P-1 outside the ceiling P2"},
	}
	for i, tc := range cases {
		s := goodSpec()
		tc.edit(&s)
		ok, why := Eligible(s, 2)
		if ok != tc.ok || !strings.Contains(why, tc.why) {
			t.Errorf("case %d: Eligible = %v %q, want %v %q", i, ok, why, tc.ok, tc.why)
		}
	}
}

// The dispatcher holds exactly what the shared hold rule holds. Each marker
// below is asserted on a bead the dispatcher would otherwise take, and the
// shared rule has to confirm the hold before Eligible's refusal counts — so a
// marker the rule stops asserting, or a rule the dispatcher stops reading,
// fails here rather than silently re-slinging a parked bead (gt-lxxo4).
func TestEligibleFollowsTheSharedHoldRule(t *testing.T) {
	t.Parallel()
	markers := []struct {
		name string
		edit func(*Spec)
	}{
		{"gt:needs-human label", func(s *Spec) { s.Labels = []string{"gt:needs-human"} }},
		{"bare needs-human label", func(s *Spec) { s.Labels = []string{"needs-human"} }},
		{"human-only label", func(s *Spec) { s.Labels = []string{dispatch.HumanOnlyLabel} }},
		{"operator label", func(s *Spec) { s.Labels = []string{"operator"} }},
		{"pinned status", func(s *Spec) { s.Status = "pinned" }},
		{"design ruling", func(s *Spec) { s.Design = "do not redispatch: park it." }},
		{"notes ruling", func(s *Spec) { s.Notes = "do not redispatch" }},
	}
	for _, tc := range markers {
		s := goodSpec()
		tc.edit(&s)
		if want := dispatch.DispatchHoldFields(s.Status, s.Labels, s.Assignee, s.Design, s.Notes, nil); want == "" {
			t.Fatalf("%s: the shared rule asserts no hold; this test is stale", tc.name)
		}
		if ok, why := Eligible(s, 2); ok {
			t.Errorf("%s: Eligible = true (%q), want a hold", tc.name, why)
		}
	}
}

// TestDispatchHoldLabelPrefixEligible pins the dispatcher's half of the hold:
// prefix rule (gt-la0djc): a bead the birds filed for the overseer to vet —
// hold:decision, hold:vet, hold:order — is not a candidate, and the refusal
// names the label. The server-side ready query cannot filter a prefix, so the
// eligibility arm is what catches it.
func TestDispatchHoldLabelPrefixEligible(t *testing.T) {
	t.Parallel()
	for _, label := range []string{"hold:decision", "hold:vet", "hold:order"} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			s := goodSpec()
			s.Labels = append(s.Labels, label)
			ok, why := Eligible(s, 2)
			if ok {
				t.Fatalf("Eligible with %q = true, want a hold", label)
			}
			if want := "hold: label " + label; why != want {
				t.Errorf("Eligible with %q refused %q, want %q", label, why, want)
			}
		})
	}
}

// TestUnvettedFollowupIsExcluded: a follow-up bead the landing feed filed wears
// gt:unvetted until vetted, and the dispatcher refuses it, filters it from the
// ready query, and does not carry it on the board (gt-m6ocj9).
func TestUnvettedFollowupIsExcluded(t *testing.T) {
	t.Parallel()
	s := goodSpec()
	s.Labels = []string{constants.LabelUnvetted}
	if ok, why := Eligible(s, 2); ok || why != "label "+constants.LabelUnvetted {
		t.Fatalf("Eligible with %s = %v %q, want a refusal naming the label", constants.LabelUnvetted, ok, why)
	}
	if !hasLabel(ReadyQueryLabels(), constants.LabelUnvetted) {
		t.Errorf("ReadyQueryLabels = %v, want %s filtered server-side", ReadyQueryLabels(), constants.LabelUnvetted)
	}
	if hasLabel(BoardCarriedLabels(), constants.LabelUnvetted) {
		t.Errorf("BoardCarriedLabels = %v, want %s not carried", BoardCarriedLabels(), constants.LabelUnvetted)
	}
}

// The ready query filters the excluded labels the tick does not have to
// report, and carries the rest: a board-carried label's bead reaches the tick
// so its skip line names the label, and every other excluded label is filtered
// server-side. A label in neither list would be fetched and refused for
// nothing; one in both would never reach the skip line (gt-q6zoo, gt-k1g3e).
func TestExcludedLabelsSplitIntoFilteredAndCarried(t *testing.T) {
	t.Parallel()
	carried := BoardCarriedLabels()
	ready := ReadyQueryLabels()
	for _, l := range ExcludedLabels() {
		inCarried := hasLabel(carried, l)
		inReady := hasLabel(ready, l)
		if inCarried == inReady {
			t.Errorf("%s: board-carried %v, ready-query filtered %v; want exactly one", l, inCarried, inReady)
		}
	}
	for _, want := range []string{CrewOnlyLabel, dispatch.HumanOnlyLabel} {
		if !hasLabel(carried, want) {
			t.Errorf("carried = %v, want %s: the tick has to name the refusal", carried, want)
		}
	}
	if !hasLabel(ready, SplitLabel) {
		t.Errorf("ready query = %v, want %s filtered server-side: a split bead is never the tick's to report", ready, SplitLabel)
	}
	if len(carried)+len(ready) != len(ExcludedLabels()) {
		t.Errorf("carried %v + ready %v do not make up ExcludedLabels %v", carried, ready, ExcludedLabels())
	}
}

// A split bead's work lives on the sibling beads it was cut into, so no seat
// takes the parent: not while a child is open, and not after the last one
// closes, since the label is the split's own record and outlasts them
// (hq-et8bc).
func TestSplitLabelKeepsTheDispatcherOff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*Spec)
	}{
		{"split label", func(s *Spec) { s.Labels = []string{SplitLabel} }},
		{"split typed by hand", func(s *Spec) { s.Labels = []string{"Split"} }},
		{"split parent whose children all closed", func(s *Spec) {
			s.Labels = []string{SplitLabel}
			s.Children = []Child{{ID: "gt-slice", Status: "closed"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := goodSpec()
			tc.edit(&s)
			if ok, why := Eligible(s, 2); ok || why != "label "+SplitLabel {
				t.Errorf("Eligible = %v %q, want a refusal naming %s", ok, why, SplitLabel)
			}
		})
	}
}

// needs-split is the overrun guard's hand-back label, not a split record, so
// the shared hold rule decides it and the split rule must not (hq-et8bc).
func TestNeedsSplitLabelStaysDispatchable(t *testing.T) {
	t.Parallel()
	const needsSplit = "needs-split"
	if hasLabel(ExcludedLabels(), needsSplit) {
		t.Fatalf("ExcludedLabels names %s: the dispatcher's own list reads the hand-back label as a split", needsSplit)
	}
	s := goodSpec()
	s.Labels = []string{needsSplit}
	ok, why := Eligible(s, 2)
	if ok {
		t.Fatalf("Eligible = true: %s stopped holding the bead", needsSplit)
	}
	if want := "hold: label " + needsSplit; why != want {
		t.Errorf("Eligible reason = %q, want %q: the shared hold decides this label, not the split rule", why, want)
	}
}

// A board-carried label is what makes a refusal reportable, and only a bead
// wearing one: the read has to leave every other refusal a silent drop
// (gt-k1g3e).
func TestBoardCarriedFollowsTheLabels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		labels []string
		want   bool
	}{
		{nil, false},
		{[]string{"review-deep"}, false},
		{[]string{CrewOnlyLabel}, true},
		{[]string{"Crew-Only"}, true},
		{[]string{dispatch.HumanOnlyLabel}, true},
		{[]string{"Human-Only"}, true},
		{[]string{"needs-human", CrewOnlyLabel}, true},
		{[]string{DispatchFailedLabel}, true},
	} {
		s := goodSpec()
		s.Labels = tc.labels
		if got := BoardCarried(s); got != tc.want {
			t.Errorf("BoardCarried(%v) = %v, want %v", tc.labels, got, tc.want)
		}
	}
}

// The ceiling is the operator's (polecat_pool.max_priority), not a constant:
// the same bead is refused at P2 and taken at P4 (gt-h2kyc).
func TestEligibleHonorsTheConfiguredCeiling(t *testing.T) {
	t.Parallel()
	s := goodSpec()
	s.Priority = 4
	if ok, why := Eligible(s, 2); ok {
		t.Errorf("P4 bead eligible at the default ceiling: %q", why)
	}
	if ok, why := Eligible(s, 4); !ok {
		t.Errorf("P4 bead refused at a P4 ceiling: %q", why)
	}
}

// A refusal is reportable as a skip line even on a bead that wears no
// board-carried label when the operator filed it expecting the dispatcher to
// take it: a type the dispatcher does not take (gt-jr5elm), or a live READY TO
// LAND block with no excluded label (gt-sm6ds0). The label's own refusal is
// the line, and the priority, kind, status and hold refusals stay silent.
func TestReportableRefusal(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		edit func(*Spec)
		want bool
	}{
		{"chore type", func(s *Spec) { s.Type = "chore" }, true},
		{"docs type", func(s *Spec) { s.Type = "docs" }, true},
		{"live block and no label", func(s *Spec) { s.SubmittedForLanding = true }, true},
		{"live block with gt:ready-to-land", func(s *Spec) { s.SubmittedForLanding = true; s.Labels = []string{"gt:ready-to-land"} }, false},
		{"live block on an assigned bead", func(s *Spec) { s.SubmittedForLanding = true; s.Assignee = "gastown/polecats/ruby" }, false},
		{"priority past the ceiling", func(s *Spec) { s.Priority = 5 }, false},
		{"unscored priority", func(s *Spec) { s.Priority = -1 }, false},
		{"epic kind", func(s *Spec) { s.Type = "epic" }, false},
		{"wisp kind", func(s *Spec) { s.Type = "molecule"; s.Ephemeral = true }, false},
		{"agent label kind", func(s *Spec) { s.Labels = []string{"gt:agent"} }, false},
		{"assigned", func(s *Spec) { s.Assignee = "gastown/polecats/ruby" }, false},
		{"deferred", func(s *Spec) { s.Status = "deferred" }, false},
		{"in progress", func(s *Spec) { s.Status = "in_progress" }, false},
		{"crew-only label", func(s *Spec) { s.Labels = []string{CrewOnlyLabel} }, false},
		{"hold on the record", func(s *Spec) { s.Labels = []string{"needs-human"} }, false},
		{"assigned chore", func(s *Spec) { s.Type = "chore"; s.Assignee = "gastown/polecats/ruby" }, false},
		{"deferred chore", func(s *Spec) { s.Type = "chore"; s.Status = "deferred" }, false},
		{"chore that is not a work bead", func(s *Spec) { s.Type = "chore"; s.Ephemeral = true }, false},
	}
	for _, tc := range cases {
		s := goodSpec()
		tc.edit(&s)
		ok, why := Eligible(s, 2)
		if ok {
			t.Fatalf("%s: eligible, want a refusal (%q)", tc.name, why)
		}
		if got := ReportableRefusal(s); got != tc.want {
			t.Errorf("%s: ReportableRefusal = %v, want %v (Eligible said %q)", tc.name, got, tc.want, why)
		}
	}
}

func TestIsDispatchType(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		typ  string
		want bool
	}{{"task", true}, {"bug", true}, {"feature", true}, {"Bug", true}, {" task ", true}, {"epic", false}, {"chore", false}, {"", false}} {
		if got := IsDispatchType(tt.typ); got != tt.want {
			t.Errorf("IsDispatchType(%q) = %v, want %v", tt.typ, got, tt.want)
		}
	}
}

func TestOrderIsPriorityThenCreatedThenID(t *testing.T) {
	t.Parallel()
	specs := []Spec{
		{ID: "gt-c", Priority: 2, CreatedAt: "2026-09-29T10:00:00Z"},
		{ID: "gt-b", Priority: 1, CreatedAt: "2026-09-29T12:00:00Z"},
		{ID: "gt-a", Priority: 2, CreatedAt: "2026-09-29T10:00:00Z"},
		{ID: "gt-d", Priority: 1, CreatedAt: "2026-09-29T11:00:00Z"},
		{ID: "gt-e", Priority: 2, CreatedAt: "garbage"},
		{ID: "gt-f", Priority: 2, CreatedAt: "2026-09-28T10:00:00Z"},
	}
	Order(specs)
	var got []string
	for _, s := range specs {
		got = append(got, s.ID)
	}
	if want := "gt-d gt-b gt-f gt-a gt-c gt-e"; strings.Join(got, " ") != want {
		t.Fatalf("order = %v, want %s", got, want)
	}
}

// randForIndex returns a source whose next draw among n is want, so a test
// can name the seat the dispatcher's random draw takes without depending on
// the package's own source.
func randForIndex(want, n int) *rand.Rand {
	for seed := int64(0); ; seed++ {
		if rand.New(rand.NewSource(seed)).Intn(n) == want {
			return rand.New(rand.NewSource(seed))
		}
	}
}

func baseBudget() Budget {
	return Budget{
		Seats: []Seat{
			{Agent: "deepseek-flash", Cap: 2},
			{Agent: "claude-sonnet", Cap: 2},
		},
		Now:  time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC),
		Rand: randForIndex(0, 2),
	}
}

func TestChooseSeat(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		live   map[string]int
		edit   func(*Budget)
		agent  string
		skip   bool
		reason string
	}{
		{name: "takes a free seat", agent: "deepseek-flash", reason: "seat deepseek-flash 1/2"},
		{name: "first seat full", live: map[string]int{"deepseek-flash": 2}, agent: "claude-sonnet"},
		{name: "over cap counts as full", live: map[string]int{"deepseek-flash": 5, "claude-sonnet": 9}, skip: true, reason: "seats full"},
		{name: "cap zero is closed", edit: func(b *Budget) { b.Seats[0].Cap = 0 }, agent: "claude-sonnet"},
		{name: "min spawn gap", edit: func(b *Budget) { b.MinSpawnGap = 4 * time.Minute; b.NewestSpawn = b.Now.Add(-time.Minute) }, skip: true, reason: "min_spawn_gap"},
		{name: "gap elapsed", edit: func(b *Budget) { b.MinSpawnGap = 4 * time.Minute; b.NewestSpawn = b.Now.Add(-5 * time.Minute) }, agent: "deepseek-flash"},
		{name: "no seats", edit: func(b *Budget) { b.Seats = nil }, skip: true, reason: "no seats"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := baseBudget()
			b.SetLive(tc.live)
			if tc.edit != nil {
				tc.edit(&b)
			}
			got := ChooseSeat(b, goodSpec())
			if got.Skip != tc.skip || got.Agent != tc.agent || !strings.Contains(got.Reason, tc.reason) {
				t.Fatalf("ChooseSeat = %+v, want agent %q skip %v reason ~%q", got, tc.agent, tc.skip, tc.reason)
			}
		})
	}
}

// The draw is uniform among the free seats of the models in the mix: an
// unlabelled bead does not always take the first seat in the list, and every
// free model's seat is reachable. A seeded source makes the choice
// reproducible, which is how the acceptance is pinned (gt-kr91q).
func TestChooseSeatDrawsAmongFreeSeats(t *testing.T) {
	t.Parallel()
	b := baseBudget()
	seen := map[string]bool{}
	for seed := int64(0); seed < 20; seed++ {
		b.Rand = rand.New(rand.NewSource(seed))
		got := ChooseSeat(b, goodSpec())
		if got.Skip {
			t.Fatalf("seed %d: no seat drawn: %s", seed, got.Reason)
		}
		seen[got.Agent] = true
	}
	for _, agent := range []string{"deepseek-flash", "claude-sonnet"} {
		if !seen[agent] {
			t.Errorf("20 seeds never drew %s: the draw is not among the mix's free seats", agent)
		}
	}

	// A full seat leaves the draw to the other one, and a pinned bead's label
	// narrows the draw to that agent's seat (no fallback).
	b.SetLive(map[string]int{"deepseek-flash": 2})
	if got := ChooseSeat(b, goodSpec()); got.Agent != "claude-sonnet" {
		t.Errorf("the only free seat was not drawn: %+v", got)
	}
	pinned := goodSpec()
	pinned.Labels = []string{"agent:claude-sonnet"}
	b.SetLive(map[string]int{})
	if got := ChooseSeat(b, pinned); got.Skip || got.Agent != "claude-sonnet" {
		t.Errorf("pinned bead drew %+v, want the claude-sonnet seat", got)
	}
}

// TestChooseSeatTownTotal pins the cap beside the per-agent ones (gt-bcpj5):
// max_total bounds the seats together, so two agents each inside their own cap
// are still refused when the town is at its total — the 5 live polecats two
// agents under their own caps produced where 3 was wanted. A town without a
// total dispatches exactly as before.
func TestChooseSeatTownTotal(t *testing.T) {
	t.Parallel()
	b := baseBudget() // flash at 2, sonnet at 2: room on both seats
	b.MaxTotal = 2
	b.SetLive(map[string]int{"deepseek-flash": 1, "claude-sonnet": 1})
	got := ChooseSeat(b, goodSpec())
	if !got.Skip {
		t.Fatalf("two seats under their own caps filled the town total: %+v", got)
	}
	if want := "over the town total: 2/2 live polecats across every seat"; got.Reason != want {
		t.Fatalf("reason = %q, want %q", got.Reason, want)
	}
	if got, want := b.Picture(), "deepseek-flash 1/2, claude-sonnet 1/2, total 2/2"; got != want {
		t.Errorf("Picture() = %q, want %q", got, want)
	}

	// A seat frees: the total is the only thing holding the dispatch.
	b.SetLive(map[string]int{"deepseek-flash": 1})
	if got := ChooseSeat(b, goodSpec()); got.Skip {
		t.Fatalf("a town under its total dispatches: %+v", got)
	}

	// The count is the town's, not the seats': a polecat on an agent no seat
	// names fills the total like any other.
	b.SetLive(map[string]int{"gpt-5": 1, "deepseek-flash": 1})
	if got := ChooseSeat(b, goodSpec()); !got.Skip || !strings.Contains(got.Reason, "2/2") {
		t.Fatalf("a live polecat off the seats must count toward the town's total: %+v", got)
	}

	// max_total 0 is the pool's silence, not a cap of zero.
	b.MaxTotal = 0
	b.SetLive(map[string]int{"deepseek-flash": 1, "claude-sonnet": 1})
	if got := ChooseSeat(b, goodSpec()); got.Skip {
		t.Fatalf("max_total 0 must not cap the town: %+v", got)
	}

	// Bump moves the total with the seat, so a tick that slings twice counts
	// two polecats and not one.
	b.MaxTotal = 3
	b.SetLive(map[string]int{})
	b.Bump("deepseek-flash", b.Now)
	b.Bump("claude-sonnet", b.Now)
	if b.LiveTotal != 2 {
		t.Fatalf("LiveTotal = %d after two bumps, want 2", b.LiveTotal)
	}
	if got := ChooseSeat(b, goodSpec()); got.Skip {
		t.Fatalf("two polecats under a total of 3: %+v", got)
	}
}

// TestTotalPrecheck is the tick's pre-check over the town total. The roster can
// read below the total while the sling's own check, which counts the draining
// sessions the roster released, reads at or over it: the tick must skip the
// candidate then, not start a sling the pool refuses (gt-97ppg).
func TestTotalPrecheck(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		maxTotal int
		live     map[string]int
		draining map[string]int
		wantSkip bool
	}{
		{"roster under the total, nothing draining", 4, map[string]int{"deepseek-flash": 1, "claude-sonnet": 1}, nil, false},
		{"draining sessions the sling counts fill the total", 4, map[string]int{"deepseek-flash": 1, "claude-sonnet": 1}, map[string]int{"claude-sonnet": 2}, true},
		{"draining one short of the total still dispatches", 4, map[string]int{"deepseek-flash": 1, "claude-sonnet": 1}, map[string]int{"claude-sonnet": 1}, false},
		{"draining on an agent no seat names counts toward the total", 4, map[string]int{"deepseek-flash": 1}, map[string]int{"gpt-unseated": 3}, true},
		{"non-positive draining is ignored", 2, map[string]int{"deepseek-flash": 1}, map[string]int{"claude-sonnet": -3}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := baseBudget()
			b.MaxTotal = tc.maxTotal
			b.SetLive(tc.live)
			b.SetDraining(tc.draining)
			got := ChooseSeat(b, goodSpec())
			if got.Skip != tc.wantSkip {
				t.Fatalf("Skip = %v (reason %q), want %v", got.Skip, got.Reason, tc.wantSkip)
			}
			if tc.wantSkip && !strings.Contains(got.Reason, "over the town total") {
				t.Errorf("reason = %q, want the town total named", got.Reason)
			}
		})
	}
}

// TestBudgetPictureNamesDeadHookedSeats pins the operator surface gt-tldj4 adds:
// a seat that holds a crashed polecat — its session gone, its bead still
// hooked, its restart due — names that occupant, so a full seat showing fewer
// live sessions than its number has a stated reason in the tick line and in the
// refusal text. A seat with no dead-hooked occupant reads exactly as before.
func TestBudgetPictureNamesDeadHookedSeats(t *testing.T) {
	t.Parallel()
	b := baseBudget()
	b.SetLive(map[string]int{"deepseek-flash": 2, "claude-sonnet": 1})
	b.SetDeadHooked(map[string]int{"deepseek-flash": 1}, nil)
	if got, want := b.Picture(), "deepseek-flash 2/2 (1 live + 1 with no session), claude-sonnet 1/2"; got != want {
		t.Fatalf("Picture() = %q, want %q", got, want)
	}

	// The refusal a full town prints carries the same note.
	b.Seats[1].Live, b.Seats[1].Cap = 2, 2
	if got := ChooseSeat(b, goodSpec()); !got.Skip || got.Reason != "seats full: deepseek-flash 2/2 (1 live + 1 with no session), claude-sonnet 2/2" {
		t.Fatalf("ChooseSeat = %+v, want the dead-hooked seat named", got)
	}

	// SetLive resets the breakdown, so a fresh count reads as before.
	b.SetLive(map[string]int{"deepseek-flash": 2, "claude-sonnet": 2})
	if got, want := b.Picture(), "deepseek-flash 2/2, claude-sonnet 2/2"; got != want {
		t.Fatalf("Picture() = %q, want %q", got, want)
	}
}

// TestBudgetPictureNamesTheInFlightPartApart pins the in-flight term of the
// tick line: a seat the tick counted above its cap names the running slings the
// roster may not show, so the reading is read as the double count it is rather
// than an admission past the cap. The count before the cap stays Live, the
// number the seat choice decides with.
func TestBudgetPictureNamesTheInFlightPartApart(t *testing.T) {
	t.Parallel()
	b := baseBudget()
	b.SetLive(map[string]int{"deepseek-flash": 4, "claude-sonnet": 1})
	b.SetInFlight(map[string]int{"deepseek-flash": 2})
	b.SetDeadHooked(map[string]int{"deepseek-flash": 1}, nil)
	if got, want := b.Picture(), "deepseek-flash 4/2 (1 live + 2 in flight (may double count) + 1 with no session), claude-sonnet 1/2"; got != want {
		t.Fatalf("Picture() = %q, want %q", got, want)
	}

	// The refusal a full town prints carries the same split.
	b.Seats[1].Live, b.Seats[1].Cap = 2, 2
	if got := ChooseSeat(b, goodSpec()); !got.Skip || !strings.Contains(got.Reason, "deepseek-flash 4/2 (1 live + 2 in flight (may double count) + 1 with no session)") {
		t.Fatalf("ChooseSeat = %+v, want the in-flight seat named", got)
	}

	// SetLive clears the in-flight term like the dead-hooked one, so a fresh
	// count reads as before.
	b.SetLive(map[string]int{"deepseek-flash": 4, "claude-sonnet": 2})
	if got, want := b.Picture(), "deepseek-flash 4/2, claude-sonnet 2/2"; got != want {
		t.Fatalf("Picture() = %q, want %q", got, want)
	}
}

// TestBudgetPictureNamesHeldSeatsAboveTheCap is the reading gt-5y87fp explains:
// a count above its cap names every seat inside it, one entry per seat
// counted, so the nine cannot be attributed to a guess.
func TestBudgetPictureNamesHeldSeatsAboveTheCap(t *testing.T) {
	t.Parallel()
	b := baseBudget()
	b.Seats = []Seat{{Agent: "deepseek-flash", Cap: 8}}
	b.SetLive(map[string]int{"deepseek-flash": 9})
	held := func(agent string) []HeldSeat {
		return []HeldSeat{
			{Agent: agent, Name: "gastown/a", State: SeatStateSession},
			{Agent: agent, Name: "gastown/b", State: SeatStateSession},
			{Agent: agent, Name: "gastown/c", State: SeatStateSession},
			{Agent: agent, Name: "gastown/d", State: SeatStateSession},
			{Agent: agent, Name: "gastown/e", State: SeatStateSession},
			{Agent: agent, Name: "gastown/f", State: SeatStateSession},
			{Agent: agent, Name: "gastown/g", State: SeatStateLanding},
			{Agent: agent, Name: "gastown/h", State: "dead-hooked"},
			{Agent: agent, Name: "gastown/i", State: SeatStateClaim},
		}
	}
	b.SetHeld(held("deepseek-flash"))
	want := "deepseek-flash 9/8 (held: gastown/a:session, gastown/b:session, gastown/c:session, gastown/d:session, gastown/e:session, gastown/f:session, gastown/g:landing, gastown/h:dead-hooked, gastown/i:claim)"
	if got := b.Picture(); got != want {
		t.Fatalf("Picture() = %q, want %q", got, want)
	}
	if got := len(strings.Split(HeldSeatList(b.Held), ", ")); got != b.Seats[0].Live {
		t.Errorf("the list names %d seats, the count is %d", got, b.Seats[0].Live)
	}

	// Each seat names the seats counted on its agent, so a second seat above
	// its cap names its own and the lists stay the counts printed beside them.
	b.Seats = append(b.Seats, Seat{Agent: "claude-sonnet", Cap: 1, Live: 2})
	b.SetHeld(append(held("deepseek-flash"), HeldSeat{Agent: "claude-sonnet", Name: "gastown/j", State: SeatStateSession}, HeldSeat{Agent: "claude-sonnet", Name: "gastown/k", State: SeatStateSession}))
	if got, want := b.Picture(), "deepseek-flash 9/8 (held: gastown/a:session, gastown/b:session, gastown/c:session, gastown/d:session, gastown/e:session, gastown/f:session, gastown/g:landing, gastown/h:dead-hooked, gastown/i:claim), claude-sonnet 2/1 (held: gastown/j:session, gastown/k:session)"; got != want {
		t.Fatalf("Picture() = %q, want %q", got, want)
	}

	// A running sling names the work it holds the seat for, in its state and
	// its name, so an operator knows which bead is in flight.
	b.Seats = b.Seats[:1]
	b.Seats[0].Live = 10
	b.SetHeld(append(held("deepseek-flash"), HeldSeat{Agent: "deepseek-flash", Name: "gastown/gt-x", State: SeatStateInFlight("gt-x")}))
	if got := b.Picture(); !strings.Contains(got, "gastown/gt-x:in-flight:gt-x") {
		t.Errorf("Picture() = %q, want the in-flight sling named with its bead", got)
	}
}

// TestBudgetPictureKeepsItsWordingAtOrUnderEveryCap holds the old lines byte
// for byte: a held-seat list is printed only for a count above its cap, so a
// seat that is merely full still reads as it always has (gt-5y87fp).
func TestBudgetPictureKeepsItsWordingAtOrUnderEveryCap(t *testing.T) {
	t.Parallel()
	b := baseBudget()
	b.SetLive(map[string]int{"deepseek-flash": 2, "claude-sonnet": 1})
	b.SetHeld([]HeldSeat{
		{Agent: "deepseek-flash", Name: "gastown/a", State: SeatStateSession},
		{Agent: "deepseek-flash", Name: "gastown/b", State: SeatStateSession},
		{Agent: "claude-sonnet", Name: "gastown/c", State: SeatStateSession},
	})
	if got, want := b.Picture(), "deepseek-flash 2/2, claude-sonnet 1/2"; got != want {
		t.Fatalf("a full seat printed a list: Picture() = %q, want %q", got, want)
	}

	// The town total above its cap prints the list too, on the total's own
	// segment, so a town over its cap is explained when no seat is.
	b.MaxTotal = 2
	if got, want := b.Picture(), "deepseek-flash 2/2, claude-sonnet 1/2, total 3/2 (held: gastown/a:session, gastown/b:session, gastown/c:session)"; got != want {
		t.Fatalf("Picture() = %q, want %q", got, want)
	}
}

// TestSplitLiveDeadNamesTheDeadHookedPartApart is the one formatter every seat
// count reads through: the tick line, `gt pool show` and the sling refusal. A
// seat with neither a dead-hooked occupant nor a sling in flight prints nothing
// extra; a seat with either prints the parts of its count, with the in-flight
// term marked as possibly double counted and a split that cannot hold named as
// such.
func TestSplitLiveDeadNamesTheDeadHookedPartApart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		total, inFlight, dead int
		wantSplit             string
		wantDeadWord          string
	}{
		{"no dead-hooked or in-flight seat adds nothing", 3, 0, 0, "", ""},
		{"one of two is dead-hooked", 2, 0, 1, "(1 live + 1 with no session)", "1 with no session"},
		{"the overshoot names its live part", 10, 0, 2, "(8 live + 2 with no session)", "2 with no session"},
		{"every session is dead-hooked", 3, 0, 3, "(0 live + 3 with no session)", "3 with no session"},
		{"a running sling is named apart from the roster", 3, 1, 0, "(2 live + 1 in flight (may double count))", ""},
		{"two running slings and no dead-hooked seat", 12, 2, 0, "(10 live + 2 in flight (may double count))", ""},
		{"a reading above a cap splits into its three parts", 11, 2, 1, "(8 live + 2 in flight (may double count) + 1 with no session)", "1 with no session"},
		{"dead-hooked seats outnumber the count", 2, 0, 3, "(counts do not add up: 0 in flight, 3 with no session, 2 counted)", "3 with no session"},
		{"in-flight and dead-hooked together outnumber the count", 2, 2, 1, "(counts do not add up: 2 in flight, 1 with no session, 2 counted)", "1 with no session"},
		{"a negative in-flight count is refused", 3, -1, 0, "(counts do not add up: -1 in flight, 0 with no session, 3 counted)", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := SplitLiveDead(tc.total, tc.inFlight, tc.dead, nil); got != tc.wantSplit {
				t.Errorf("SplitLiveDead(%d, %d, %d) = %q, want %q", tc.total, tc.inFlight, tc.dead, got, tc.wantSplit)
			}
			if got := DeadHookedCount(tc.dead, nil); got != tc.wantDeadWord {
				t.Errorf("DeadHookedCount(%d) = %q, want %q", tc.dead, got, tc.wantDeadWord)
			}
		})
	}
}

// TestSplitLiveDeadRefusesANegativeDeadHookedCount pins the refusal for a
// negative dead-hooked count, which the split must not print as a live figure.
func TestSplitLiveDeadRefusesANegativeDeadHookedCount(t *testing.T) {
	t.Parallel()
	if got, want := SplitLiveDead(3, 0, -1, nil), "(counts do not add up: 0 in flight, -1 with no session, 3 counted)"; got != want {
		t.Errorf("SplitLiveDead(3, 0, -1) = %q, want %q", got, want)
	}
}

// TestDeadHookedCountNamesItsClasses names the dead-hooked seats by their
// disposition class: the larger count first, then by name (gt-4h6z5c). ending
// and needs-recovery print the words that say who acts (gt-2jxns2); a class of
// another name prints as it is.
func TestDeadHookedCountNamesItsClasses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		n       int
		classes map[string]int
		want    string
	}{
		{"classes sort by count, then name", 4, map[string]int{"unread": 1, "idle-submitted": 2, "idle-recovery-needed": 1}, "4 with no session (2 idle-submitted, 1 idle-recovery-needed, 1 unread)"},
		{"ending clears itself and needs-recovery waits for the overseer", 4, map[string]int{"ending": 3, "needs-recovery": 1}, "4 with no session (3 ending (clears itself), 1 needs the overseer)"},
		{"another class beside them prints as it is", 4, map[string]int{"ending": 1, "idle-submitted": 3}, "4 with no session (3 idle-submitted, 1 ending (clears itself))"},
		{"a class of another name prints as before", 4, map[string]int{"idle-submitted": 2, "unread": 2}, "4 with no session (2 idle-submitted, 2 unread)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := DeadHookedCount(tc.n, tc.classes); got != tc.want {
				t.Errorf("DeadHookedCount(%d, %v) = %q, want %q", tc.n, tc.classes, got, tc.want)
			}
		})
	}
}

// TestHeldSeatListNamesTheTwoClasses prints a held seat of class ending or
// needs-recovery in the words the dead-hooked count uses, and any other state as
// it is, so the pool line and the reconciliation lists say the same thing
// (gt-2jxns2).
func TestHeldSeatListNamesTheTwoClasses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state string
		want  string
	}{
		{"ending clears itself", "ending", "gastown/a:ending (clears itself)"},
		{"needs-recovery waits for the overseer", "needs-recovery", "gastown/a:needs the overseer"},
		{"another state prints as it is", "idle-submitted", "gastown/a:idle-submitted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := HeldSeatList([]HeldSeat{{Name: "gastown/a", State: tc.state}}); got != tc.want {
				t.Errorf("HeldSeatList(state %q) = %q, want %q", tc.state, got, tc.want)
			}
		})
	}
}

// TestClassWordAwaitingPatrol prints a held seat and a dead-hooked count of class
// awaiting-patrol in words that say the patrol acts next, not that nobody does
// (gt-2wem8f).
func TestClassWordAwaitingPatrol(t *testing.T) {
	t.Parallel()
	const word = "waiting for the patrol to judge it"
	t.Run("held seat", func(t *testing.T) {
		t.Parallel()
		if got, want := HeldSeatList([]HeldSeat{{Name: "gastown/a", State: "awaiting-patrol"}}), "gastown/a:"+word; got != want {
			t.Errorf("HeldSeatList(awaiting-patrol) = %q, want %q", got, want)
		}
	})
	t.Run("dead-hooked count", func(t *testing.T) {
		t.Parallel()
		if got, want := DeadHookedCount(1, map[string]int{"awaiting-patrol": 1}), "1 with no session (1 "+word+")"; got != want {
			t.Errorf("DeadHookedCount(1, awaiting-patrol) = %q, want %q", got, want)
		}
	})
}

// TestDeadHookedCountWithNoClassIsUnchanged keeps the plain term when no class is
// known, when the classes fall short of or pass the count, and when one is negative.
// A ending or needs-recovery class whose sum misses the count names nothing either
// (gt-2jxns2).
func TestDeadHookedCountWithNoClassIsUnchanged(t *testing.T) {
	t.Parallel()
	for _, classes := range []map[string]int{
		nil,
		{"unread": 1},
		{"unread": 3, "idle-submitted": 2},
		{"unread": 3, "idle-submitted": -1},
		{"ending": 3, "needs-recovery": 1},
	} {
		if got, want := DeadHookedCount(2, classes), "2 with no session"; got != want {
			t.Errorf("DeadHookedCount(2, %v) = %q, want %q", classes, got, want)
		}
	}
}

// TestSplitLiveDeadCarriesTheClasses hands the classes through the split, so the
// tick line and gt pool show name them where they print the dead-hooked term.
func TestSplitLiveDeadCarriesTheClasses(t *testing.T) {
	t.Parallel()
	got := SplitLiveDead(11, 0, 4, map[string]int{"unread": 1, "idle-submitted": 2, "idle-recovery-needed": 1})
	if want := "(7 live + 4 with no session (2 idle-submitted, 1 idle-recovery-needed, 1 unread))"; got != want {
		t.Errorf("SplitLiveDead(11, 0, 4, classes) = %q, want %q", got, want)
	}
}

// TestNoSessionCountSaysNoSessionNotDeadHooked is gt-oyne3v's word: a seat no
// tmux session holds is counted "with no session", because half the seats the
// operator read as dead-hooked were working a bead a moment before their
// session existed.
func TestNoSessionCountSaysNoSessionNotDeadHooked(t *testing.T) {
	t.Parallel()
	if got, want := DeadHookedCount(2, nil), "2 with no session"; got != want {
		t.Errorf("DeadHookedCount(2) = %q, want %q", got, want)
	}
	if got := DeadHookedCount(2, map[string]int{"unread": 2}); strings.Contains(got, "dead-hooked") {
		t.Errorf("DeadHookedCount(2, classes) = %q, want the word dead-hooked gone", got)
	}
}

// TestNoSessionCountPrintsWorkingAsWorking keeps the class the data reads: a
// seat whose agent state says working prints as working, because a polecat that
// crashed mid-work leaves the same state and the count carries no measurement
// that tells a young seat apart (gt-gzaica).
func TestNoSessionCountPrintsWorkingAsWorking(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		n       int
		classes map[string]int
		want    string
	}{
		{"working keeps its own word", 3, map[string]int{"working": 2, "unread": 1}, "3 with no session (2 working, 1 unread)"},
		{"a working class that does not sum keeps the plain word", 2, map[string]int{"working": 3}, "2 with no session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := DeadHookedCount(tc.n, tc.classes); got != tc.want {
				t.Errorf("DeadHookedCount(%d, %v) = %q, want %q", tc.n, tc.classes, got, tc.want)
			}
		})
	}
}

// TestSplitLiveDeadUsesTheNoSessionWording carries the same word through the
// split, so the tick line, gt pool show and the sling refusal say it too, and
// through the refusal line that names the counts a split cannot hold
// (gt-oyne3v).
func TestSplitLiveDeadUsesTheNoSessionWording(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		total, inFlight, dead int
		want                  string
	}{
		{"the split names the seat with no session", 2, 0, 1, "(1 live + 1 with no session)"},
		{"the refusal names the counts with no session", 2, 0, 3, "(counts do not add up: 0 in flight, 3 with no session, 2 counted)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := SplitLiveDead(tc.total, tc.inFlight, tc.dead, nil); got != tc.want {
				t.Errorf("SplitLiveDead(%d, %d, %d) = %q, want %q", tc.total, tc.inFlight, tc.dead, got, tc.want)
			}
		})
	}
}

// TestBudgetPictureCarriesTheDeadHookedClasses checks the Budget path: a seat's
// classes reach the picture, and SetLive clears them (gt-4h6z5c).
func TestBudgetPictureCarriesTheDeadHookedClasses(t *testing.T) {
	t.Parallel()
	b := baseBudget()
	b.SetLive(map[string]int{"deepseek-flash": 2, "claude-sonnet": 1})
	b.SetDeadHooked(map[string]int{"deepseek-flash": 1}, map[string]map[string]int{"deepseek-flash": {"unread": 1}})
	if got, want := b.Picture(), "deepseek-flash 2/2 (1 live + 1 with no session (1 unread)), claude-sonnet 1/2"; got != want {
		t.Fatalf("Picture() = %q, want %q", got, want)
	}
	b.SetLive(map[string]int{"deepseek-flash": 2, "claude-sonnet": 1})
	if got, want := b.Picture(), "deepseek-flash 2/2, claude-sonnet 1/2"; got != want {
		t.Fatalf("Picture() after SetLive = %q, want %q", got, want)
	}
	// The picture renders classes only with a dead-hooked count, so the cleared
	// classes are checked on the seat: SetLive must not keep a stale class map.
	for _, s := range b.Seats {
		if s.DeadClasses != nil {
			t.Errorf("SetLive kept DeadClasses %v on %s, want nil", s.DeadClasses, s.Agent)
		}
	}
}

// A release gives back only the charge a bump made. A bump charges the total
// whether or not a seat names the agent, and a release gives back exactly one
// such charge — so the two are symmetric for an agent off the seats, and a
// release with no bump behind it leaves the roster and the seats alone rather
// than showing the town emptier than they do and opening room at max_total that
// no seat has (gt-b5847).
func TestBudgetReleaseGivesBackOnlyASeatCharge(t *testing.T) {
	t.Parallel()

	t.Run("bump then release returns the seat and the total", func(t *testing.T) {
		t.Parallel()
		b := baseBudget()
		b.Bump("deepseek-flash", b.Now)
		b.Release("deepseek-flash")
		if b.Seats[0].Live != 0 || b.LiveTotal != 0 {
			t.Fatalf("round trip: seat live %d, total %d, want 0 and 0", b.Seats[0].Live, b.LiveTotal)
		}
	})
	t.Run("a bump on an agent no seat names is given back", func(t *testing.T) {
		t.Parallel()
		b := baseBudget()
		b.Bump("gpt-5", b.Now)
		if b.LiveTotal != 1 {
			t.Fatalf("live total = %d after an unseated bump, want 1: the total counts every live polecat", b.LiveTotal)
		}
		b.Release("gpt-5")
		if b.LiveTotal != 0 {
			t.Fatalf("live total = %d after releasing the unseated bump, want 0", b.LiveTotal)
		}
		for _, s := range b.Seats {
			if s.Live != 0 {
				t.Fatalf("releasing an unseated agent moved seat %s to live %d", s.Agent, s.Live)
			}
		}
	})
	t.Run("a stray release with no bump leaves a live seat alone", func(t *testing.T) {
		t.Parallel()
		b := baseBudget()
		b.SetLive(map[string]int{"deepseek-flash": 1})
		b.Release("deepseek-flash")
		if b.Seats[0].Live != 1 || b.LiveTotal != 1 {
			t.Fatalf("stray release: seat live %d, total %d, want 1 and 1", b.Seats[0].Live, b.LiveTotal)
		}
	})
	t.Run("a release for an agent no seat names leaves the total alone", func(t *testing.T) {
		t.Parallel()
		b := baseBudget()
		b.SetLive(map[string]int{"gpt-5": 1})
		b.Release("gpt-5")
		if b.LiveTotal != 1 {
			t.Fatalf("live total = %d after releasing an unseated agent, want 1", b.LiveTotal)
		}
	})
	t.Run("two bumps give back one charge per release", func(t *testing.T) {
		t.Parallel()
		b := baseBudget()
		b.Bump("deepseek-flash", b.Now)
		b.Bump("deepseek-flash", b.Now)
		b.Release("deepseek-flash")
		if b.Seats[0].Live != 1 || b.LiveTotal != 1 {
			t.Fatalf("after bump, bump, release: seat live %d, total %d, want 1 and 1", b.Seats[0].Live, b.LiveTotal)
		}
		b.Release("deepseek-flash")
		if b.Seats[0].Live != 0 || b.LiveTotal != 0 {
			t.Fatalf("after a second release: seat live %d, total %d, want 0 and 0", b.Seats[0].Live, b.LiveTotal)
		}
	})
	t.Run("an agent named by two seats moves one seat and the total per charge", func(t *testing.T) {
		t.Parallel()
		b := baseBudget()
		b.Seats = append(b.Seats, Seat{Agent: "deepseek-flash", Cap: 2})
		b.Bump("deepseek-flash", b.Now)
		if b.Seats[0].Live != 1 || b.Seats[2].Live != 0 || b.LiveTotal != 1 {
			t.Fatalf("bump on duplicate seats: %d, %d, total %d, want 1, 0, 1 (the first seat keeps it)",
				b.Seats[0].Live, b.Seats[2].Live, b.LiveTotal)
		}
		b.Release("deepseek-flash")
		if b.Seats[0].Live != 0 || b.Seats[2].Live != 0 || b.LiveTotal != 0 {
			t.Fatalf("duplicate seats: %d, %d, total %d, want all 0", b.Seats[0].Live, b.Seats[2].Live, b.LiveTotal)
		}
	})
}

func TestBudgetBumpAndPicture(t *testing.T) {
	t.Parallel()
	b := baseBudget()
	b.SetLive(map[string]int{"claude-sonnet": 1})
	b.Bump("claude-sonnet", b.Now)
	if b.Seats[1].Live != 2 || !b.NewestSpawn.Equal(b.Now) {
		t.Fatalf("bump: %+v", b)
	}
	if got := b.Picture(); got != "deepseek-flash 0/2, claude-sonnet 2/2" {
		t.Errorf("picture = %q", got)
	}
}

func TestRetryOnContention(t *testing.T) {
	t.Parallel()
	contention := errors.New("bd mol bond: Error 1213 (40001): serialization failure: this transaction conflicts")
	var slept []time.Duration
	sleep := func(d time.Duration) { slept = append(slept, d) }
	jitter := rand.New(rand.NewSource(1))

	t.Run("succeeds after contention", func(t *testing.T) {
		slept = nil
		calls := 0
		n, err := RetryOnContention(RetryAttempts, sleep, jitter, func() error {
			calls++
			if calls < 3 {
				return contention
			}
			return nil
		})
		if err != nil || n != 3 || len(slept) != 2 {
			t.Fatalf("n=%d err=%v slept=%v", n, err, slept)
		}
		for _, d := range slept {
			if d < RetryBackoffMin/2 || d > RetryBackoffMax {
				t.Errorf("backoff %v outside bounds", d)
			}
		}
	})
	t.Run("gives up after attempts", func(t *testing.T) {
		slept = nil
		calls := 0
		n, err := RetryOnContention(RetryAttempts, sleep, jitter, func() error { calls++; return contention })
		if !IsSerializationFailure(err) || n != RetryAttempts || calls != RetryAttempts || len(slept) != RetryAttempts-1 {
			t.Fatalf("n=%d calls=%d err=%v slept=%d", n, calls, err, len(slept))
		}
	})
	t.Run("other errors do not retry", func(t *testing.T) {
		slept = nil
		calls := 0
		n, err := RetryOnContention(RetryAttempts, sleep, jitter, func() error { calls++; return errors.New("connection refused") })
		if err == nil || n != 1 || calls != 1 || len(slept) != 0 {
			t.Fatalf("n=%d calls=%d err=%v", n, calls, err)
		}
	})
}

// A budget with no Rand is what the production tick runs: the draw falls back
// to the package source, which must still reach every free seat.
func TestChooseSeatDefaultSourceReachesEveryFreeSeat(t *testing.T) {
	t.Parallel()
	b := baseBudget()
	b.Rand = nil
	seen := map[string]bool{}
	// Each draw lands on a given seat with probability 1/2, so missing one seat
	// in 200 draws has probability 2^-199.
	for range 200 {
		seen[ChooseSeat(b, goodSpec()).Agent] = true
	}
	if !seen["deepseek-flash"] || !seen["claude-sonnet"] || len(seen) != 2 {
		t.Errorf("200 unseeded draws reached %v, want both free seats", seen)
	}
}

// A bead pinned with an agent: label is slung only onto a seat of that agent. A
// free seat of another agent is not a fallback: the bead waits, and the skip
// says which seat it waits for.
func TestChooseSeatPinnedAgent(t *testing.T) {
	t.Parallel()
	b := Budget{
		Seats: []Seat{
			{Agent: "deepseek-flash", Cap: 2},
			{Agent: "claude-sonnet", Cap: 2},
		},
		Now:  time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC),
		Rand: randForIndex(0, 2),
	}
	pinned := goodSpec()
	pinned.Labels = []string{"scheduled:deep-review-risk", "agent:claude-sonnet"}

	// Both seats are free: the draw reaches only the Claude seat, because the
	// pin is that agent's.
	if got := ChooseSeat(b, pinned); got.Skip || got.Agent != "claude-sonnet" {
		t.Errorf("pinned bead took %+v, want the claude-sonnet seat", got)
	}
	// A bead without the label draws among both free seats.
	b.Rand = randForIndex(0, 2)
	if got := ChooseSeat(b, goodSpec()); got.Agent != "deepseek-flash" {
		t.Errorf("unpinned bead took %+v, want the drawn free seat", got)
	}

	// The pinned agent's seat is full and the flash seat is free: wait, never fall back.
	b.Seats[1].Live = 2
	got := ChooseSeat(b, pinned)
	if !got.Skip || got.Agent != "" || !strings.Contains(got.Reason, "waiting for a claude-sonnet seat (free seats left alone: deepseek-flash)") {
		t.Errorf("pinned bead with its seat full = %+v, want a skip that names the seat and the free seat it left alone", got)
	}

	// An agent that has no seat in the pool at all is a different, louder skip.
	orphan := goodSpec()
	orphan.Labels = []string{"agent:deepseek-pro"}
	got = ChooseSeat(b, orphan)
	if !got.Skip || !strings.Contains(got.Reason, "deepseek-pro, which has no seat in the pool (free seats left alone: deepseek-flash)") {
		t.Errorf("bead pinned to an agent with no seat = %+v", got)
	}

	// Two different pins conflict and nothing is guessed; the same pin twice, or in
	// another case or padded, is one pin.
	two := goodSpec()
	two.Labels = []string{"agent:claude-sonnet", "agent:deepseek-flash"}
	b.Seats[1].Live = 0
	if got := ChooseSeat(b, two); !got.Skip || !strings.Contains(got.Reason, "conflicting agent: labels") {
		t.Errorf("conflicting pins = %+v, want a skip", got)
	}
	same := goodSpec()
	same.Labels = []string{"agent:claude-sonnet", " Agent:claude-sonnet "}
	if got := ChooseSeat(b, same); got.Skip || got.Agent != "claude-sonnet" {
		t.Errorf("a repeated pin = %+v, want the claude-sonnet seat", got)
	}

	// The town total still caps a pinned bead like any other.
	b.MaxTotal, b.LiveTotal = 2, 2
	if got := ChooseSeat(b, pinned); !got.Skip || !strings.Contains(got.Reason, "over the town total") {
		t.Errorf("pinned bead over the town total = %+v", got)
	}
}

// A pinned-only seat is never drawn for an unlabelled bead, nor for a bead
// pinned to another agent; a bead labeled for its agent still takes it within
// its cap (gt-zor86).
func TestChooseSeatPinnedOnly(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	flash := func(live int) Seat { return Seat{Agent: "deepseek-flash", Cap: 1, Live: live, PinnedOnly: true} }
	sonnet := Seat{Agent: "claude-sonnet", Cap: 2}

	// The pinned-only seat is the only free seat, so an unlabelled bead must
	// skip rather than draw it.
	unlabelled := Budget{Seats: []Seat{flash(0)}, Now: now, Rand: randForIndex(0, 1)}
	if got := ChooseSeat(unlabelled, goodSpec()); !got.Skip || got.Agent != "" || got.Reason != "seats full: deepseek-flash 0/1" {
		t.Errorf("unlabelled bead drew a pinned-only seat, or skipped for another reason: %+v", got)
	}

	// With an open seat of another agent, the unlabelled bead takes that one.
	mixed := Budget{Seats: []Seat{flash(0), sonnet}, Now: now, Rand: randForIndex(0, 1)}
	if got := ChooseSeat(mixed, goodSpec()); got.Skip || got.Agent != "claude-sonnet" {
		t.Errorf("unlabelled bead with a pinned-only and an open seat = %+v, want claude-sonnet", got)
	}

	// A bead pinned to another agent never reaches the pinned-only seat.
	other := goodSpec()
	other.Labels = []string{"agent:claude-sonnet"}
	if got := ChooseSeat(mixed, other); got.Skip || got.Agent != "claude-sonnet" {
		t.Errorf("claude-sonnet bead = %+v, want the claude-sonnet seat", got)
	}
	onlyFlash := Budget{Seats: []Seat{flash(0), {Agent: "claude-sonnet", Cap: 2, Live: 2}}, Now: now}
	if got := ChooseSeat(onlyFlash, other); !got.Skip || got.Agent != "" {
		t.Errorf("claude-sonnet bead drew the pinned-only seat: %+v", got)
	}

	// A bead labelled for the pinned-only seat's agent takes it, within its cap.
	pinned := goodSpec()
	pinned.Labels = []string{"agent:deepseek-flash"}
	if got := ChooseSeat(unlabelled, pinned); got.Skip || got.Agent != "deepseek-flash" {
		t.Errorf("bead pinned to the pinned-only seat = %+v, want deepseek-flash", got)
	}
	full := Budget{Seats: []Seat{flash(1)}, Now: now}
	if got := ChooseSeat(full, pinned); !got.Skip || !strings.Contains(got.Reason, "waiting for a deepseek-flash seat") {
		t.Errorf("pinned bead with its pinned-only seat full = %+v, want a wait", got)
	}

	// The window still governs a pinned-only seat: shut at 21:00, the pinned
	// bead waits for it to open rather than taking it.
	windowed := Seat{Agent: "deepseek-flash", Cap: 1, PinnedOnly: true, Window: nightWindow()}
	shut := Budget{Seats: []Seat{windowed}, Now: time.Date(2026, 10, 23, 21, 0, 0, 0, time.UTC)}
	if got := ChooseSeat(shut, pinned); !got.Skip || got.Agent != "" || !strings.Contains(got.Reason, "closed until 08:00") {
		t.Errorf("pinned bead on a shut pinned-only seat = %+v, want a closed-until skip", got)
	}
	open := Budget{Seats: []Seat{windowed}, Now: now}
	if got := ChooseSeat(open, pinned); got.Skip || got.Agent != "deepseek-flash" {
		t.Errorf("pinned bead on an open pinned-only seat = %+v, want deepseek-flash", got)
	}
}

// nightWindow is a seat window shut from 20:00 until 08:00 UTC, so a budget
// clock at 21:00 reads it closed and a clock at noon reads it open.
func nightWindow() *config.Window {
	return &config.Window{StartMin: 20 * 60, EndMin: 8 * 60, Loc: time.UTC}
}

func TestClosedSeatTakesNoSpawn(t *testing.T) {
	t.Parallel()
	shut := time.Date(2026, 10, 19, 21, 0, 0, 0, time.UTC)
	closed := Seat{Agent: "deepseek-flash", Cap: 3, Live: 1, Window: nightWindow()}
	if closed.FreeAt(shut) {
		t.Fatal("a closed seat with room must not be free")
	}
	b := Budget{
		Seats: []Seat{{Agent: "claude-sonnet", Cap: 1, Live: 1}, closed},
		Now:   shut,
		Rand:  randForIndex(0, 2),
	}
	got := ChooseSeat(b, goodSpec())
	if !got.Skip || got.Agent != "" {
		t.Fatalf("every open seat full and one closed: %+v, want a skip", got)
	}
	if want := "deepseek-flash 1/3 (closed until 08:00)"; !strings.Contains(got.Reason, want) {
		t.Errorf("reason %q lacks the closed seat in the picture %q", got.Reason, want)
	}
	// An unpinned bead goes to the open seat, never the closed one.
	b.Seats[0].Live = 0
	if got := ChooseSeat(b, goodSpec()); got.Skip || got.Agent != "claude-sonnet" {
		t.Errorf("unpinned bead took %+v, want the open claude-sonnet seat", got)
	}
}

func TestPinnedBeadWaitsOnClosedSeat(t *testing.T) {
	t.Parallel()
	b := Budget{
		Seats: []Seat{
			{Agent: "claude-sonnet", Cap: 3},
			{Agent: "deepseek-flash", Cap: 3, Window: nightWindow()},
		},
		Now:  time.Date(2026, 10, 19, 21, 0, 0, 0, time.UTC),
		Rand: randForIndex(0, 2),
	}
	pinned := goodSpec()
	pinned.Labels = []string{AgentLabelPrefix + "deepseek-flash"}
	got := ChooseSeat(b, pinned)
	if !got.Skip || got.Agent != "" {
		t.Fatalf("pinned bead took %+v; it must wait", got)
	}
	if want := "waiting for a deepseek-flash seat, closed until 08:00 (free seats left alone: claude-sonnet)"; !strings.Contains(got.Reason, want) {
		t.Errorf("reason = %q, want it to contain %q", got.Reason, want)
	}
}

// A seat's window is read at choice time, not snapshotted when the budget was
// built: a tick whose board read and first sling carry it past 20:00 must not
// sling onto the flash seat it saw open at 19:59:58 (gt-t8new). The seating is
// pinned to the flash seat so the closed seat is the only one either choice can
// report; the pinned half is the wait the closed seat already owes.
func TestChooseSeatRechecksTheWindowAtChoiceTime(t *testing.T) {
	t.Parallel()
	b := Budget{
		Seats: []Seat{{Agent: "deepseek-flash", Cap: 2, Window: nightWindow()}},
		Now:   time.Date(2026, 10, 19, 19, 59, 58, 0, time.UTC),
	}
	spec := goodSpec()
	spec.Labels = []string{AgentLabelPrefix + "deepseek-flash"}
	if got := ChooseSeat(b, spec); got.Skip || got.Agent != "deepseek-flash" {
		t.Fatalf("before the boundary = %+v, want the flash seat", got)
	}

	// The board read and contention retries carry the tick across the boundary.
	b.Now = time.Date(2026, 10, 19, 20, 0, 1, 0, time.UTC)
	got := ChooseSeat(b, spec)
	if !got.Skip || got.Agent != "" {
		t.Fatalf("a seat that shut mid-tick took %+v, want a skip", got)
	}
	if want := "closed until 08:00"; !strings.Contains(got.Reason, want) {
		t.Errorf("reason = %q, want it to name the seat closed (%q)", got.Reason, want)
	}

	// An unpinned bead is not drawn onto it either, on the same clock.
	got = ChooseSeat(b, goodSpec())
	if !got.Skip || got.Agent != "" || !strings.Contains(got.Reason, "closed until 08:00") {
		t.Fatalf("unpinned bead at the shut seat = %+v, want a skip naming the window", got)
	}

	// The window is read both ways: a seat shut when the budget was built and
	// open by choice time takes the bead.
	b.Now = time.Date(2026, 10, 20, 8, 0, 1, 0, time.UTC)
	if got := ChooseSeat(b, spec); got.Skip || got.Agent != "deepseek-flash" {
		t.Fatalf("after the window opened = %+v, want the flash seat", got)
	}
}

// A budget with no clock cannot read a windowed seat, so it must not draw one.
// The Closed/OpensAt snapshot made a zero Budget.Now harmless; carrying the
// window must not quietly read it at year one and depend on the hour that
// happens to name (gt-t8new).
func TestChooseSeatZeroClockDoesNotDrawAWindowedSeat(t *testing.T) {
	t.Parallel()
	b := Budget{Seats: []Seat{{Agent: "deepseek-flash", Cap: 2, Window: nightWindow()}}}
	if got := ChooseSeat(b, goodSpec()); !got.Skip || got.Agent != "" || !strings.Contains(got.Reason, "no clock") {
		t.Fatalf("unpinned bead with no clock = %+v, want a skip naming the missing clock", got)
	}
	spec := goodSpec()
	spec.Labels = []string{AgentLabelPrefix + "deepseek-flash"}
	if got := ChooseSeat(b, spec); !got.Skip || got.Agent != "" || !strings.Contains(got.Reason, "closed, no clock") {
		t.Fatalf("pinned bead with no clock = %+v, want a skip naming the missing clock", got)
	}
	if pic := b.Picture(); !strings.Contains(pic, "closed, no clock") {
		t.Errorf("picture = %q, want it to name the window the zero clock cannot read", pic)
	}
}

// The overseer-first labels keep the dispatcher off a bead the way their old
// names do: Eligible refuses it under the label's own name, and the ready
// query names it so the server drops the bead before it is fetched (gt-ft52x).
func TestOverseerFirstLabelsKeepTheDispatcherOff(t *testing.T) {
	t.Parallel()
	labels := []string{
		dispatch.OverseerOnlyLabel,
		dispatch.OperatorOnlyLabel,
		dispatch.NeedsOverseerLabel,
		dispatch.NeedsOperatorLabel,
		constants.LabelQuestionHeld,
		"needs-overseer",
		"needs-operator",
	}
	ready := ReadyQueryLabels()
	for _, label := range labels {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			s := goodSpec()
			s.Labels = []string{label}
			if ok, why := Eligible(s, 2); ok || why != "label "+label {
				t.Errorf("Eligible with %q = %v %q, want a refusal naming the label", label, ok, why)
			}
			if !hasLabel(ready, label) {
				t.Errorf("ReadyQueryLabels = %v, want %q filtered server-side", ready, label)
			}
		})
	}
}
