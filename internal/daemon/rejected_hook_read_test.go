package daemon

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

func TestHookWasRejected(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, hook, status, assignee, wantKeep string
		want                                   bool
		readErr                                error
	}{
		{name: "open unassigned rework", hook: "gt-rework", status: "open", want: true},
		{name: "hooked with an assignee", hook: "gt-hooked", status: "hooked", assignee: "slit"},
		{name: "failed read keeps the seat", hook: "gt-down", status: "open", readErr: errors.New("connection refused"), wantKeep: "cannot read its hook bead gt-down: connection refused"},
		{name: "absent bead", hook: "gt-absent"},
		{name: "blank hook is not read", hook: "  ", readErr: errors.New("connection refused")},
	} {
		r := newRecordReap(t, recordReapOpts{agentErr: tc.readErr})
		if tc.status != "" {
			if _, err := r.agents.Create(beads.CreateOptions{ID: tc.hook, Title: tc.hook, Labels: []string{land.LabelRework}, Assignee: tc.assignee}); err != nil {
				t.Fatal(err)
			}
			if err := r.agents.Update(tc.hook, beads.UpdateOptions{Status: &tc.status}); err != nil {
				t.Fatal(err)
			}
		}
		if rejected, keep := r.host.hookWasRejected(tc.hook); rejected != tc.want || keep != tc.wantKeep {
			t.Errorf("%s: hookWasRejected(%q) = (%v, %q), want (%v, %q)", tc.name, tc.hook, rejected, keep, tc.want, tc.wantKeep)
		}
	}
}
