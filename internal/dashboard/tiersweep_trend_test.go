package dashboard

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// The feed carries no tiersweep block (gt-os24si): the poll that published it
// and State.TierSweep are gone, while System updates reads the sweep reader
// itself. The first row sets State.TierSweep by reflection when the unchanged
// code still has the field, so that code encodes the removed key and fails.
// The last two rows fail there because State still carries TierSweep and Config
// still carries the interval that started its poll.
func TestStateCarriesNoTierSweep(t *testing.T) {
	t.Parallel()

	sweeps := []TierSweepRow{{Rig: "gastown", SHA: "a9be03e4"}}
	h := NewHub(Config{
		TierSweep:     func() *TierSweep { return &TierSweep{Running: &TierSweepRun{Rig: "gastown"}, Sweeps: sweeps} },
		SystemUpdates: func() *SystemUpdates { return NewSystemUpdates(sweeps, nil, nil, false) },
	})
	h.pollSystemUpdates()

	st := h.State()
	if f := reflect.ValueOf(&st).Elem().FieldByName("TierSweep"); f.IsValid() {
		f.Set(reflect.ValueOf(&TierSweep{Sweeps: sweeps}))
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if strings.Contains(string(raw), `"tiersweep"`) {
		t.Errorf("the encoded state carries the removed tiersweep key: %s", raw)
	}
	su := h.State().SystemUpdates
	if su == nil || len(su.Sweeps) != 1 || su.Sweeps[0].SHA != "a9be03e4" {
		t.Fatalf("System updates = %+v, want the sweep reader's one sweep", su)
	}
	if su.Now == nil || su.Now.Sweep == nil || su.Now.Sweep.Rig != "gastown" {
		t.Errorf("System updates Now = %+v, want the running sweep its poll read", su.Now)
	}
	if _, ok := reflect.TypeOf(State{}).FieldByName("TierSweep"); ok {
		t.Error("State still carries TierSweep: the removed poll still has a field to publish")
	}
	if _, ok := reflect.TypeOf(Config{}).FieldByName("TierSweepEvery"); ok {
		t.Error("Config still carries TierSweepEvery: a page that wires the reader would start the removed poll")
	}
}
