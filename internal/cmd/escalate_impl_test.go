package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/notify"
)

// TestEscalateStaleReescalationCarriesThreadID: a re-escalation mail must
// carry the escalation id as its ThreadID, as the original escalation's mail
// does. Without it the router mints a random thread:<id> label, and
// `gt escalate close` — which closes the open delivery beads labelled
// thread:<escalation id> — never closes this one.
func TestEscalateStaleReescalationCarriesThreadID(t *testing.T) {
	t.Parallel()
	result := &beads.ReescalationResult{
		ID: "hq-kl7", Title: "disk full", OldSeverity: "medium",
		NewSeverity: "high", ReescalationNum: 1,
	}
	msg := reescalationMail(result, "gastown/witness", "gastown/crew/operator")
	if msg.ThreadID != result.ID {
		t.Fatalf("re-escalation ThreadID = %q, want the escalation id %q", msg.ThreadID, result.ID)
	}

	// The router labels the delivery bead thread:<ThreadID>; escalate close
	// closes exactly the beads carrying that label.
	db := beadsfake.New(beadsfake.WithPrefix("hq"))
	db.Seed(beads.Issue{
		ID: "hq-deliv", Title: "re-escalation", Status: "open",
		Labels: []string{"gt:message", "thread:" + msg.ThreadID},
	})
	n, err := closeEscalationDeliveryBeads(db, result.ID, "gastown/witness")
	if err != nil || n != 1 {
		t.Fatalf("closeEscalationDeliveryBeads = (%d, %v), want (1, nil)", n, err)
	}
	issue, err := db.Show("hq-deliv")
	if err != nil {
		t.Fatalf("show delivery bead: %v", err)
	}
	if issue.Status != "closed" {
		t.Errorf("delivery bead status = %q, want closed", issue.Status)
	}
}

// TestEscalateListJSONEmptyIsArray: with no live escalations the JSON list is
// [] rather than null, so a script can index it without a nil check.
func TestEscalateListJSONEmptyIsArray(t *testing.T) {
	t.Parallel()
	var out, errOut bytes.Buffer
	if err := listEscalations(&out, &errOut, beadsfake.New(beadsfake.WithPrefix("hq")), false, true); err != nil {
		t.Fatalf("listEscalations: %v", err)
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(out.Bytes(), &entries); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out.String())
	}
	if entries == nil {
		t.Fatalf("empty list JSON = %s, want []", strings.TrimSpace(out.String()))
	}
	if len(entries) != 0 {
		t.Fatalf("empty list JSON has %d entries: %s", len(entries), out.String())
	}
}

// TestEscalateStaleDryRunJSON: `gt escalate stale --dry-run --json` emits the
// JSON plan even though the dry run never reaches the real-run JSON branch.
// Skipped entries stay in the plan with the reason they were skipped: a script
// reading the dry run needs to see the escalations it would leave alone, not
// only the ones it would bump.
func TestEscalateStaleDryRunJSON(t *testing.T) {
	t.Parallel()
	escalation := func(id, title, severity string, reescalations int) *beads.Issue {
		return &beads.Issue{
			ID:    id,
			Title: title,
			Description: beads.FormatEscalationDescription(title, &beads.EscalationFields{
				Severity:          severity,
				Reason:            "disk full",
				EscalatedBy:       "gastown/witness",
				ReescalationCount: reescalations,
			}),
		}
	}
	stale := []*beads.Issue{
		escalation("hq-esc1", "disk full", "medium", 0),
		escalation("hq-esc2", "already critical", "critical", 0),
		escalation("hq-esc3", "flapping", "high", 3),
	}

	var out bytes.Buffer
	if err := writeEscalateStaleDryRun(&out, stale, "4h0m0s", 3, true); err != nil {
		t.Fatalf("writeEscalateStaleDryRun: %v", err)
	}
	var plan []beads.ReescalationResult
	if err := json.Unmarshal(out.Bytes(), &plan); err != nil {
		t.Fatalf("dry-run --json is not JSON: %v\n%s", err, out.String())
	}
	want := []beads.ReescalationResult{
		{ID: "hq-esc1", Title: "disk full", OldSeverity: "medium", NewSeverity: "high", ReescalationNum: 1},
		{ID: "hq-esc2", Title: "already critical", OldSeverity: "critical", NewSeverity: "critical",
			Skipped: true, SkipReason: "already at critical severity"},
		{ID: "hq-esc3", Title: "flapping", OldSeverity: "high",
			Skipped: true, SkipReason: "already at max reescalations (3)"},
	}
	if len(plan) != len(want) {
		t.Fatalf("plan has %d entries, want %d: %s", len(plan), len(want), out.String())
	}
	for i, got := range plan {
		if got != want[i] {
			t.Errorf("plan[%d] = %+v, want %+v", i, got, want[i])
		}
	}
}

// TestPrintCreatedEscalationRoutedTo: the text "Routed to:" line lists every
// route action, not only the mail targets, so a HIGH escalation routed to a
// bead and email:human does not read as if nobody was told. An empty route
// prints "none".
func TestPrintCreatedEscalationRoutedTo(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		actions []string
		want    string
	}{
		{"bead and email", []string{"bead", "email:human"}, "  Routed to: bead, email:human"},
		{"empty route", nil, "  Routed to: none"},
		{"mail target kept", []string{"bead", "mail:gastown/witness", "email:human"},
			"  Routed to: bead, mail:gastown/witness, email:human"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			r := escalateRun{out: &out}
			res := &notify.RaiseResult{ID: "hq-esc1", Actions: tc.actions, Targets: notify.MailTargets(tc.actions)}
			r.printCreatedEscalation(res, "high")
			if !strings.Contains(out.String(), tc.want+"\n") {
				t.Errorf("output has no line %q:\n%s", tc.want, out.String())
			}
		})
	}
}

// checkCloseWarning runs escalationCloseWarning with a fake show, failing when
// the warning or the number of show calls differs from want.
func checkCloseWarning(t *testing.T, escalation, bead *beads.Issue, err error, want string, wantCalls int) {
	t.Helper()
	calls := 0
	got := escalationCloseWarning(escalation, func(string) (*beads.Issue, error) {
		calls++
		return bead, err
	})
	if got != want {
		t.Errorf("escalationCloseWarning() = %q, want %q", got, want)
	}
	if calls != wantCalls {
		t.Errorf("show called %d time(s), want %d", calls, wantCalls)
	}
}

// TestEscalationCloseWarningNamesTheBlocker: one open blocker names the bead,
// the blocker and its status.
func TestEscalationCloseWarningNamesTheBlocker(t *testing.T) {
	t.Parallel()
	escalation := &beads.Issue{Description: "severity: high\nrelated_bead: gt-drtxgx"}
	bead := &beads.Issue{Dependencies: []beads.IssueDep{{ID: "gt-1gqscv", Status: "open", DependencyType: "blocks"}}}
	checkCloseWarning(t, escalation, bead, nil,
		"warning: gt-drtxgx still depends on unresolved gt-1gqscv (open): the patrol will defer gt-drtxgx and release the seat; close this escalation after gt-1gqscv lands", 1)
}

// TestEscalationCloseWarningNamesTheLowestBlocker: two open blockers name the
// lowest ID only.
func TestEscalationCloseWarningNamesTheLowestBlocker(t *testing.T) {
	t.Parallel()
	escalation := &beads.Issue{Description: "severity: high\nrelated_bead: gt-drtxgx"}
	deps := []beads.IssueDep{{ID: "gt-zzz", Status: "open", DependencyType: "blocks"}, {ID: "gt-aaa", Status: "open", DependencyType: "blocks"}}
	checkCloseWarning(t, escalation, &beads.Issue{Dependencies: deps}, nil,
		"warning: gt-drtxgx still depends on unresolved gt-aaa (open): the patrol will defer gt-drtxgx and release the seat; close this escalation after gt-aaa lands", 1)
}

// TestEscalationCloseWarningSilentCases: a closed dependency alone, no related
// bead (the bead is never read), a failed show and a nil issue each answer "".
func TestEscalationCloseWarningSilentCases(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		description string
		bead        *beads.Issue
		err         error
		wantCalls   int
	}{
		{"closed dependency alone", "related_bead: gt-drtxgx", &beads.Issue{Dependencies: []beads.IssueDep{{ID: "gt-1gqscv", Status: "closed", DependencyType: "blocks"}}}, nil, 1},
		{"no related bead", "", &beads.Issue{Dependencies: []beads.IssueDep{{ID: "gt-1gqscv", Status: "open", DependencyType: "blocks"}}}, nil, 0},
		{"show error", "related_bead: gt-drtxgx", nil, errors.New("bd show failed"), 1},
		{"nil issue", "related_bead: gt-drtxgx", nil, nil, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkCloseWarning(t, &beads.Issue{Description: tc.description}, tc.bead, tc.err, "", tc.wantCalls)
		})
	}
}

// TestEscalationCloseWarningStatusUnread: a blocker whose status is empty or
// only spaces has no status to name, so the warning reads "status unread".
func TestEscalationCloseWarningStatusUnread(t *testing.T) {
	t.Parallel()
	want := "warning: gt-drtxgx still depends on unresolved gt-1gqscv (status unread): the patrol will defer gt-drtxgx and release the seat; close this escalation after gt-1gqscv lands"
	cases := []struct{ name, status string }{{"empty", ""}, {"blank", "   "}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			escalation := &beads.Issue{Description: "severity: high\nrelated_bead: gt-drtxgx"}
			bead := &beads.Issue{Dependencies: []beads.IssueDep{{ID: "gt-1gqscv", Status: tc.status, DependencyType: "blocks"}}}
			checkCloseWarning(t, escalation, bead, nil, want, 1)
		})
	}
}

// escalateCloseFake holds escalation hq-esc1, whose related bead is related,
// and the builder closeEscalation's output goes to.
func escalateCloseFake(t *testing.T, related string) (*beadsfake.Fake, *strings.Builder) {
	t.Helper()
	bd := beadsfake.New(beadsfake.WithPrefix("hq"))
	if _, err := bd.Create(beads.CreateOptions{ID: "hq-esc1", Title: "[HIGH] seat held",
		Labels: []string{"gt:escalation"}, Description: "severity: high\nrelated_bead: " + related}); err != nil {
		t.Fatalf("create escalation: %v", err)
	}
	return bd, &strings.Builder{}
}

// TestEscalateClosePrintsTheWarning: an escalation whose related bead has an
// open blocker prints the close line and the warning after it, and the close
// returns nil.
func TestEscalateClosePrintsTheWarning(t *testing.T) {
	t.Parallel()
	bd, out := escalateCloseFake(t, "gt-related")
	for _, id := range []string{"gt-related", "gt-blocker"} {
		if _, err := bd.Create(beads.CreateOptions{ID: id, Title: "held work"}); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}
	if err := bd.AddDependency("gt-related", "gt-blocker"); err != nil {
		t.Fatalf("add dependency: %v", err)
	}

	if err := closeEscalation(bd, out, "hq-esc1", "gastown/witness"); err != nil {
		t.Fatalf("close: %v", err)
	}
	if got := out.String(); !strings.Contains(got, "Escalation closed: hq-esc1") {
		t.Errorf("output = %q, want the close line", got)
	} else if !strings.Contains(got, "still depends on unresolved gt-blocker (open)") {
		t.Errorf("output = %q, want the warning after the close line", got)
	}
}

// TestEscalateCloseWithoutAWarning: the warning's read of the related bead
// fails, so the close prints its line and no warning, and returns nil.
func TestEscalateCloseWithoutAWarning(t *testing.T) {
	t.Parallel()
	bd, out := escalateCloseFake(t, "gt-gone") // no such bead: the read fails

	if err := closeEscalation(bd, out, "hq-esc1", "gastown/witness"); err != nil {
		t.Fatalf("close: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, "Escalation closed: hq-esc1") || strings.Contains(got, "Warning:") {
		t.Errorf("output = %q, want the close line and no warning", got)
	}
}

// TestEscalateCloseReturnsTheCloseError: a close the store refuses is the
// close's error, and no close line prints.
func TestEscalateCloseReturnsTheCloseError(t *testing.T) {
	t.Parallel()
	bd := beadsfake.New(beadsfake.WithPrefix("hq"))
	var out strings.Builder
	if err := closeEscalation(bd, &out, "hq-missing", "gastown/witness"); err == nil {
		t.Error("close of a missing escalation = nil, want an error")
	}
	if out.Len() != 0 {
		t.Errorf("output = %q, want none", out.String())
	}
}
