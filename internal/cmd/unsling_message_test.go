package cmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// The success line says what unsling did — released the work bead from the
// agent — and what it did not do: the seat's agent bead is unchanged. The line
// it replaced ("hook cleared") led an overseer to read a stopped seat as free
// (gt-bi57a3).
func TestUnslingMessageSaysWhatItDid(t *testing.T) {
	t.Parallel()
	const agent = "gastown/polecats/p1"
	store := beadsfake.New()
	is := seedAssigned(t, store, agent, beads.IssueStatusHooked)

	out := &bytes.Buffer{}
	cmd := &cobra.Command{}
	cmd.SetOut(out)
	open := func(string) beads.Client { return store }
	if err := unslingHook(cmd, agent, t.TempDir(), "", "", false, false, open); err != nil {
		t.Fatalf("unslingHook: %v", err)
	}

	got := out.String()
	for _, want := range []string{is.ID, agent, "agent bead", "not changed"} {
		if !strings.Contains(got, want) {
			t.Errorf("output %q does not name %q", got, want)
		}
	}
	if strings.Contains(got, "hook cleared") {
		t.Errorf("output %q still says \"hook cleared\", which reads as the seat's agent bead released", got)
	}
}
