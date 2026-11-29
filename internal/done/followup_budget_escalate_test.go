package done

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/land"
)

// TestFollowupBudgetRefusalAsksForAnEscalation drives a follow-up bead past the
// diff budget through checkBranchForSubmit and reads the refusal the seat is
// handed: it asks for an escalation naming the bead before the ESCALATED run
// end, because a seat that ends only ESCALATED raises nothing (gt-f1mj9p).
func TestFollowupBudgetRefusalAsksForAnEscalation(t *testing.T) {
	t.Parallel()
	g := git.NewGitWithExec(t.TempDir(), func(c git.ExecCall) (string, string, error) {
		switch c.Args()[0] {
		case "merge-base":
			return "base000\n", "", nil
		case "diff":
			return "81\t0\ta.go\n", "", nil
		}
		return "", "", fmt.Errorf("unexpected git call: git %s", strings.Join(c.Args(), " "))
	})
	r := &doneRun{g: g, out: new(bytes.Buffer),
		opts: doneOptions{polecatEnv: true, allowReverts: true, allowThrowawayPaths: true}}
	followup := &beads.Issue{ID: "gt-abc123", Labels: []string{land.FollowUpLabel}}

	err := checkBranchForSubmit(r, doneSubmission{sourceIssue: followup}, "origin/main")
	if err == nil {
		t.Fatal("checkBranchForSubmit() = nil, want the follow-up budget refusal")
	}
	refusal := err.Error()
	escalate, end := `gt escalate -s medium "gt-abc123: follow-up over the diff budget"`, "gt done --status ESCALATED"
	atEscalate, atEnd := strings.Index(refusal, escalate), strings.Index(refusal, end)
	if atEscalate < 0 || atEnd < 0 || atEscalate > atEnd {
		t.Fatalf("refusal must ask for %q before %q:\n%s", escalate, end, refusal)
	}
}
