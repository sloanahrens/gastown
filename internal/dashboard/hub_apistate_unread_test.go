package dashboard

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// A /api/state answer taken before any health read names that health unknown
// and says it was not read yet, whichever way the wait ends, so a caller that
// reads once sees a stated unknown rather than neither green nor an error. A
// health that did read, even one that failed, keeps its own verdict and line.
func TestAnswerStateNamesAnUnreadHealth(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name        string
		health      func() Health
		seed        Health
		fire        bool
		leave       bool
		wantVerdict string
		wantLine    string
	}{
		{
			name:        "the bound fires with no health read",
			health:      func() Health { return Health{} },
			fire:        true,
			wantVerdict: "unknown",
			wantLine:    "health not read yet",
		},
		{
			name:        "the request context ends with no health read",
			health:      func() Health { return Health{} },
			leave:       true,
			wantVerdict: "unknown",
			wantLine:    "health not read yet",
		},
		{
			name:        "a read that failed keeps its verdict and line",
			health:      func() Health { return Health{} },
			seed:        Health{Line: "the health read failed", Verdict: "red"},
			fire:        true,
			wantVerdict: "red",
			wantLine:    "the health read failed",
		},
		{
			name:        "no health reader answers as today",
			wantVerdict: "",
			wantLine:    "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := NewHub(Config{Health: c.health, Now: func() time.Time { return now }})
			h.state.Health = c.seed
			boundTimer(h, c.fire)
			ctx := context.Background()
			if c.leave {
				var leave context.CancelFunc
				ctx, leave = context.WithCancel(ctx)
				leave()
			}

			st := askAPIState(t, h, ctx, "the /api/state request did not answer")

			assert.Equal(t, c.wantVerdict, st.Health.Verdict, "the verdict")
			assert.Equal(t, c.wantLine, st.Health.Line, "the line")
			assert.True(t, st.Health.ReadAt.IsZero(), "the answer invents no read time")
		})
	}
}
