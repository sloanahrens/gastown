package gocacheprog

import (
	"maps"
	"slices"
	"testing"
	"time"
)

func TestDecideOrphans(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }
	now := at(100)
	tests := []struct {
		name        string
		orphans     []string
		firstSeen   map[string]time.Time
		protectFrom time.Time
		wantDel     []string
		wantKeep    map[string]time.Time
	}{
		{name: "first sighting kept with no live journal", orphans: []string{"aa"}, wantKeep: map[string]time.Time{"aa": now}},
		{name: "first sighting kept beside a live journal", orphans: []string{"aa"}, protectFrom: at(5), wantKeep: map[string]time.Time{"aa": now}},
		{name: "recorded deleted with no live journal", orphans: []string{"aa"}, firstSeen: map[string]time.Time{"aa": at(1)}, wantDel: []string{"aa"}},
		{name: "recorded before protectFrom deleted", orphans: []string{"aa"}, firstSeen: map[string]time.Time{"aa": at(1)}, protectFrom: at(5), wantDel: []string{"aa"}},
		{name: "recorded at protectFrom kept", orphans: []string{"aa"}, firstSeen: map[string]time.Time{"aa": at(5)}, protectFrom: at(5), wantKeep: map[string]time.Time{"aa": at(5)}},
		{name: "recorded after protectFrom kept", orphans: []string{"aa"}, firstSeen: map[string]time.Time{"aa": at(7)}, protectFrom: at(5), wantKeep: map[string]time.Time{"aa": at(7)}},
		{name: "no longer orphan forgotten", firstSeen: map[string]time.Time{"aa": at(1)}, wantKeep: map[string]time.Time{}},
		{
			name:        "mixed batch",
			orphans:     []string{"aa", "bb", "cc", "dd"},
			firstSeen:   map[string]time.Time{"aa": at(1), "bb": at(9), "cc": at(3), "ee": at(2)},
			protectFrom: at(5),
			wantDel:     []string{"aa", "cc"},
			wantKeep:    map[string]time.Time{"bb": at(9), "dd": now},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			del, keep := decideOrphans(tc.orphans, tc.firstSeen, tc.protectFrom, now)
			if !slices.Equal(del, tc.wantDel) {
				t.Errorf("deleted %v, want %v", del, tc.wantDel)
			}
			if !maps.EqualFunc(keep, tc.wantKeep, func(a, b time.Time) bool { return a.Equal(b) }) {
				t.Errorf("kept %v, want %v", keep, tc.wantKeep)
			}
		})
	}
}
