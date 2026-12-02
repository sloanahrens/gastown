package dashboard

import (
	"testing"
	"time"
)

// TestReworkReadIsStamped: a good read stamps SourceRework, and a nil one is a
// failure that keeps the last good table (gt-o5jkij).
func TestReworkReadIsStamped(t *testing.T) {
	t.Parallel()
	t.Run("a good read stamps and a nil read keeps the last table", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
		good := &Rework{Windows: []ReworkWindow{{Name: "last 7 days"}}}
		read := good
		h := NewHub(Config{Now: func() time.Time { return now }, Rework: func() *Rework { return read }})
		h.pollRework()
		st := h.State()
		if r := st.Reads[SourceRework]; st.Rework != good || r.Error || !r.At.Equal(now) {
			t.Fatalf("a good read left rework %+v, reads %+v", st.Rework, r)
		}
		read = nil
		h.pollRework()
		st = h.State()
		if st.Rework != good {
			t.Errorf("a nil read replaced the last good table with %+v", st.Rework)
		}
		if r := st.Reads[SourceRework]; !r.Error || !r.Stale || !r.At.Equal(now) {
			t.Errorf("a nil rework read is not marked failed and stale: %+v", r)
		}
	})

	t.Run("a hub with no reader records nothing", func(t *testing.T) {
		t.Parallel()
		h := NewHub(Config{})
		h.pollRework()
		st := h.State()
		if st.Rework != nil {
			t.Errorf("a hub with no rework reader carries %+v", st.Rework)
		}
		if r, ok := st.Reads[SourceRework]; ok {
			t.Errorf("a hub with no rework reader recorded a read: %+v", r)
		}
	})
}
