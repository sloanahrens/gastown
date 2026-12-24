package daemon

import (
	"time"

	"github.com/steveyegge/gastown/internal/beads"
)

// stubPlaced lists the beads a pass reads; the pass only ever reads them.
type stubPlaced struct{ all []*beads.Issue }

func (s stubPlaced) Placed(time.Time) ([]*beads.Issue, error) { return s.all, nil }
