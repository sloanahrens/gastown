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
	at := func(age time.Duration) string { return now.Add(-age).Format(time.RFC3339Nano) }
	line := func(hash string) string { return "Directives: sha256 " + hash + " 2026-12-23" }
	raw := func(id, assignee, status, updated, notes string) *beads.Issue {
		return &beads.Issue{ID: id, Assignee: assignee, Status: status, UpdatedAt: updated, Notes: notes}
	}
	cases := []struct {
		name string
		list []*beads.Issue
		want []string
	}{
		{"current last line is not named", []*beads.Issue{raw("gt-capable", "town/crew/capable", "in_progress", at(hour), line(current))}, nil},
		{"old last line after a current one is not named", []*beads.Issue{raw("gt-toast", "town/crew/toast", "in_progress", at(hour), line(current)+"\n"+line(old))}, nil},
		{"other digests only is named", []*beads.Issue{raw("gt-wren", "town/crew/wren", "in_progress", at(hour), line(old)+"\n"+line(old+"9"))}, []string{"wren"}},
		{"no proof line is named", []*beads.Issue{raw("gt-fox", "town/crew/fox", "in_progress", at(hour), "handed off")}, []string{"fox"}},
		{"one char past a current hash is named", []*beads.Issue{raw("gt-jay", "town/crew/jay", "in_progress", at(hour), line(current+"c"))}, []string{"jay"}},
		{"empty updated_at is named unreadable", []*beads.Issue{raw("gt-elm", "town/crew/elm", "in_progress", "", line(current))}, []string{"elm (updated_at unreadable)"}},
		{"malformed updated_at is named unreadable", []*beads.Issue{raw("gt-ash", "town/crew/ash", "in_progress", "not-a-time", line(current))}, []string{"ash (updated_at unreadable)"}},
		{"overseer, wrong assignee, open and 8 days old are not named", []*beads.Issue{
			raw("gt-overseer", "town/overseer", "in_progress", at(hour), ""),
			raw("gt-eagle", "town/crew/fox", "in_progress", at(hour), ""),
			raw("gt-kite", "town/crew/kite", "open", at(hour), ""),
			raw("gt-owl", "town/crew/owl", "in_progress", at(8*24*hour), ""),
		}, nil},
		{"bead exactly 7 days old is named", []*beads.Issue{raw("gt-heron", "town/crew/heron", "in_progress", at(7*24*hour), "")}, []string{"heron"}},
		{"nil bead and list order", []*beads.Issue{
			nil,
			raw("gt-toast", "town/crew/toast", "in_progress", at(hour), line(old)),
			raw("gt-fox", "town/crew/fox", "in_progress", at(hour), ""),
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
