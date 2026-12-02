package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
)

func intp(n int) *int { return &n }

// The panel is a join: the queue names the rigs and carries their work, and the
// polecat seats say which of them are working.
func TestRigRowsJoinTheQueueAndTheSeats(t *testing.T) {
	t.Parallel()
	q := &Queue{Rigs: []Rig{
		{Name: "gastown", Ready: intp(4), Landing: intp(1)},
		{Name: "mango", Parked: true, Ready: intp(2), Landing: intp(3)},
	}}
	polecats := []Polecat{
		{Rig: "gastown", Name: "a", State: StateIdle},
		{Rig: "gastown", Name: "b", State: StateWorking},
		{Rig: "gastown", Name: "c", State: StateStalled},
		{Rig: "mango", Name: "d", State: StateIdle},
		{Rig: "mango", Name: "e", State: StateIdle},
		{Rig: "om", Name: "f", State: StateIdle}, // a rig the queue did not name gets no row
	}
	rows := RigRows(q, polecats)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want one per queue rig", rows)
	}
	g, m := rows[0], rows[1]
	if g.Name != "gastown" || g.Parked || *g.Working != 1 || *g.Ready != 4 || *g.Landing != 1 {
		t.Errorf("gastown = %+v (only the working polecat counts as working)", g)
	}
	if m.Name != "mango" || !m.Parked || *m.Working != 0 || *m.Ready != 2 || *m.Landing != 3 {
		t.Errorf("mango = %+v (a parked rig keeps its row and its numbers)", m)
	}
	if q.Rigs[0].Working != nil {
		t.Error("the queue's own rows must not be written through")
	}
}

// A count the reader could not make is absent from the payload, so the page can
// tell it from a zero it did read.
func TestRigRowsCountsAreAbsentWhenUnreadableAndZeroWhenRead(t *testing.T) {
	t.Parallel()
	q := &Queue{Rigs: []Rig{
		{Name: "gastown", Ready: intp(0), Landing: intp(0)},
		{Name: "beads"}, // its store could not be read
	}}
	b, err := json.Marshal(RigRows(q, []Polecat{}))
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"name":"gastown","working":0,"ready":0,"landing":0},{"name":"beads","working":0}]`
	if string(b) != want {
		t.Errorf("payload = %s\nwant       %s", b, want)
	}
}

// Working counts the rig's polecats in state working, read from the seat list. A
// rig with none working reads zero, and a failed seat read leaves it unknown. A
// stalled polecat is not working.
func TestRigRowsCountWorking(t *testing.T) {
	t.Parallel()
	q := &Queue{Rigs: []Rig{{Name: "gastown"}, {Name: "mango"}}}
	polecats := []Polecat{
		{Rig: "gastown", Name: "a", State: StateWorking},
		{Rig: "gastown", Name: "b", State: StateWorking},
		{Rig: "gastown", Name: "c", State: StateIdle},
		{Rig: "gastown", Name: "d", State: StateStalled},
		{Rig: "mango", Name: "e", State: StateIdle},
	}
	b, err := json.Marshal(RigRows(q, polecats))
	if err != nil {
		t.Fatal(err)
	}
	if want := `[{"name":"gastown","working":2},{"name":"mango","working":0}]`; string(b) != want {
		t.Errorf("payload = %s\nwant       %s", b, want)
	}
	b, err = json.Marshal(RigRows(q, nil))
	if err != nil {
		t.Fatal(err)
	}
	if want := `[{"name":"gastown"},{"name":"mango"}]`; string(b) != want {
		t.Errorf("unread payload = %s, want %s (no working count)", b, want)
	}
}

// A failed seat read is not a town of no polecats: every working count is
// unknown.
func TestRigRowsLeaveWorkingUnknownWhenTheSeatReadFailed(t *testing.T) {
	t.Parallel()
	q := &Queue{Rigs: []Rig{{Name: "gastown", Ready: intp(1), Landing: intp(0)}}}
	b, err := json.Marshal(RigRows(q, nil))
	if err != nil {
		t.Fatal(err)
	}
	if want := `[{"name":"gastown","ready":1,"landing":0}]`; string(b) != want {
		t.Errorf("payload = %s, want %s", b, want)
	}
}

func TestRigRowsWithoutAQueueReading(t *testing.T) {
	t.Parallel()
	if rows := RigRows(nil, []Polecat{{Rig: "gastown", State: StateIdle}}); rows != nil {
		t.Errorf("rows = %+v, want none before the queue reports", rows)
	}
}

// A rig row carries only what the Rigs panel draws. The open-seat count and the
// name theme with its samples are retired, while the working count the panel
// shows stays (gt-eeaiie).
func TestRigRowCarriesNoRetiredKeys(t *testing.T) {
	t.Parallel()
	q := &Queue{Rigs: []Rig{{Name: "gastown", Ready: intp(1), Landing: intp(0)}}}
	b, err := json.Marshal(RigRows(q, []Polecat{{Rig: "gastown", Name: "a", State: StateWorking}}))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"seats"`, `"theme"`, `"names"`} {
		if strings.Contains(string(b), key) {
			t.Errorf("encoded rig row carries the retired key %s: %s", key, b)
		}
	}
	if !strings.Contains(string(b), `"working":1`) {
		t.Errorf("encoded rig row has no working count: %s", b)
	}
}
