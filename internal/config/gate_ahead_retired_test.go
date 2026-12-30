package config

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

// TestRetiredGateAheadKeyStillDecodes pins that gate_ahead is retired
// (hq-mq8py): a landing_worker block that still holds it decodes without
// error, its other fields are read, and the raw block is kept verbatim.
func TestRetiredGateAheadKeyStillDecodes(t *testing.T) {
	t.Parallel()
	raw := `{"rigs":["gastown"],"min_ready":3}`
	body := `{"patrols":{"landing_worker":{"enabled":true,"interval":"45s","rigs":["gastown"],"gate_ahead":` + raw + `}}}`
	var cfg DaemonPatrolConfig
	if err := DecodeJSONFile("daemon.json", []byte(body), &cfg); err != nil {
		t.Fatalf("retired gate_ahead = %v, want it to decode", err)
	}
	lw := cfg.Patrols.LandingWorker
	if lw == nil {
		t.Fatal("landing_worker decoded as nil")
	}
	if !lw.Enabled || lw.IntervalStr != "45s" || !slices.Equal(lw.Rigs, []string{"gastown"}) {
		t.Errorf("landing_worker = %+v, want enabled, interval 45s and rigs [gastown] read", lw)
	}
	if got := string(lw.GateAhead); got != raw {
		t.Errorf("gate_ahead = %s, want it kept verbatim as %s", got, raw)
	}
	if got := reflect.TypeOf(lw.GateAhead); got != reflect.TypeOf(json.RawMessage(nil)) {
		t.Errorf("GateAhead has type %v, want json.RawMessage", got)
	}
	if _, ok := reflect.TypeOf(&LandingWorkerConfig{}).MethodByName("GateAheadFor"); ok {
		t.Error("*LandingWorkerConfig has method GateAheadFor; want none, gate ahead is deleted")
	}
}
