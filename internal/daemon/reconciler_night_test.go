package daemon

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestReconcilerNightDuties: a taken night leaves backup and the gc of a
// database it does not hold, keeps the rest in input order, and never modifies
// the input; an untaken night keeps every duty (gt-ab8okf).
func TestReconcilerNightDuties(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		duties, held []string
		taken        bool
		keep, left   []string
	}{
		{name: "an untaken night keeps every duty", duties: []string{"backup", "gc:hq", "archive", "town_state"}, held: []string{"hq"}, keep: []string{"backup", "gc:hq", "archive", "town_state"}},
		{name: "a taken night leaves backup", duties: []string{"backup"}, held: []string{"hq"}, taken: true, left: []string{"backup"}},
		{name: "a taken night leaves the gc of a database it does not hold", duties: []string{"gc:other"}, held: []string{"hq"}, taken: true, left: []string{"gc:other"}},
		{name: "a taken night keeps a held database's gc, archive and town_state in input order", duties: []string{"gc:hq", "archive", "town_state"}, held: []string{"hq"}, taken: true, keep: []string{"gc:hq", "archive", "town_state"}},
		{name: "a taken night splits a mixed input, keeping each side's order", duties: []string{"gc:other", "backup", "gc:hq", "archive", "town_state"}, held: []string{"hq"}, taken: true, keep: []string{"gc:hq", "archive", "town_state"}, left: []string{"gc:other", "backup"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			input := append([]string(nil), tt.duties...)
			keep, left := reconcilerNightDuties(tt.duties, tt.held, tt.taken)
			assert.Equal(t, tt.keep, keep, "keep")
			assert.Equal(t, tt.left, left, "left")
			assert.Equal(t, input, tt.duties, "the input is unchanged")
		})
	}
}
