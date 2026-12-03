package dashboard

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// TestStateCarriesNoReworkNumbers pins that the dashboard's rework numbers
// reader is gone (gt-wmlcbl): no panel drew it, so the feed no longer carries
// the document and no poll starts for it. The first row sets State.ReworkNumbers
// by reflection while the unchanged code still has the field, so that code
// encodes the removed key and fails; the last rows fail there because State
// still carries the document and Config still carries the reader and the
// interval that started its poll.
func TestStateCarriesNoReworkNumbers(t *testing.T) {
	t.Parallel()

	h := NewHub(Config{})
	st := h.State()
	if f := reflect.ValueOf(&st).Elem().FieldByName("ReworkNumbers"); f.IsValid() && f.CanSet() {
		f.Set(reflect.ValueOf(json.RawMessage(`{"numbers":{"week":"2026-11-09"}}`)))
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if strings.Contains(string(raw), `"rework_numbers"`) {
		t.Errorf("the encoded state carries the removed rework_numbers key: %s", raw)
	}
	if _, ok := reflect.TypeOf(State{}).FieldByName("ReworkNumbers"); ok {
		t.Error("State still carries ReworkNumbers: the removed poll still has a field to publish")
	}
	if _, ok := reflect.TypeOf(Config{}).FieldByName("ReworkNumbers"); ok {
		t.Error("Config still carries ReworkNumbers: a page that wires the reader would start the removed poll")
	}
	if _, ok := reflect.TypeOf(Config{}).FieldByName("ReworkNumbersEvery"); ok {
		t.Error("Config still carries ReworkNumbersEvery: a page that wires the reader would start the removed poll")
	}
}
