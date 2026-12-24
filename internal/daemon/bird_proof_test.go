package daemon

import (
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
)

func TestStaleBirdProofs(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	const current, old, hour = "0123456789ab", "ba9876543210", time.Hour
	bead := func(id, assignee, status string, age time.Duration, notes string) *beads.Issue {
		return &beads.Issue{ID: id, Assignee: assignee, Status: status, UpdatedAt: now.Add(-age).Format(time.RFC3339Nano), Notes: notes}
	}
	cases := []struct {
		name string
		list []*beads.Issue
		want []string
	}{
		{"current last line is not named", []*beads.Issue{
			bead("gt-capable", "town/crew/capable", "in_progress", hour, "Directives: sha256 "+current+" 2026-12-23"),
		}, nil},
		{"old last line after a current one is named", []*beads.Issue{
			bead("gt-toast", "town/crew/toast", "in_progress", hour,
				"Directives: sha256 "+current+" 2026-12-22\nDirectives: sha256 "+old+" 2026-12-23"),
		}, []string{"toast"}},
		{"no proof line is named", []*beads.Issue{bead("gt-fox", "town/crew/fox", "in_progress", hour, "handed off")}, []string{"fox"}},
		{"overseer, wrong assignee, open and 8 days old are not named", []*beads.Issue{
			bead("gt-overseer", "town/overseer", "in_progress", hour, ""),
			bead("gt-eagle", "town/crew/fox", "in_progress", hour, ""),
			bead("gt-kite", "town/crew/kite", "open", hour, ""),
			bead("gt-owl", "town/crew/owl", "in_progress", 8*24*hour, ""),
		}, nil},
		{"bead exactly 7 days old is named", []*beads.Issue{
			bead("gt-heron", "town/crew/heron", "in_progress", 7*24*hour, ""),
		}, []string{"heron"}},
		{"nil bead and list order", []*beads.Issue{
			nil,
			bead("gt-toast", "town/crew/toast", "in_progress", hour, "Directives: sha256 "+old+" 2026-12-23"),
			bead("gt-fox", "town/crew/fox", "in_progress", hour, ""),
		}, []string{"toast", "fox"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			hashes := map[string]bool{current: true}
			if got := staleBirdProofs(tc.list, hashes, now); !slices.Equal(got, tc.want) {
				t.Errorf("staleBirdProofs named %q, want %q", got, tc.want)
			}
		})
	}
}
