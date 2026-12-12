package config

import (
	"encoding/json"
	"testing"
)

// presubmit_command: a seat runs one fixed command, never a config-supplied
// string; unset and "make presubmit" validate, any other value is refused (gt-tgcc40).
func TestSandboxProfilePresubmitCommand(t *testing.T) {
	t.Parallel()
	// wantErr is the exact error; "" means valid.
	tests := []struct{ name, value, wantErr string }{
		{name: "unset validates"},
		{name: "make presubmit validates", value: "make presubmit"},
		{name: "make gate is refused", value: "make gate", wantErr: `sandboxes.gastown.presubmit_command "make gate": want "make presubmit"`},
		{name: "true is refused", value: "true", wantErr: `sandboxes.gastown.presubmit_command "true": want "make presubmit"`},
		{name: "a shell chain is refused", value: "make presubmit; id", wantErr: `sandboxes.gastown.presubmit_command "make presubmit; id": want "make presubmit"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s", PresubmitCommand: tc.value}
			err := p.Validate("gastown")
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate: %v", err)
				}
				return
			}
			if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("Validate = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

// A local tier's seat_presubmit_command folds over the repo tier's, as the other
// commands do (gt-tgcc40, overseer ruling 12-12).
func TestMergeSettingsCommandFoldsSeatPresubmitCommand(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		repo, local *MergeQueueConfig
		want        string
	}{
		{name: "a local value over a repo tier without it", repo: &MergeQueueConfig{}, local: &MergeQueueConfig{SeatPresubmitCommand: "make presubmit"}, want: "make presubmit"},
		{name: "a local tier without it keeps the repo value", repo: &MergeQueueConfig{SeatPresubmitCommand: "make presubmit"}, local: &MergeQueueConfig{}, want: "make presubmit"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := MergeSettingsCommand(tc.repo, tc.local).SeatPresubmitCommand; got != tc.want {
				t.Fatalf("SeatPresubmitCommand = %q, want %q", got, tc.want)
			}
		})
	}
}

// seat_presubmit_command decodes into MergeQueueConfig, and an empty object
// leaves it empty (gt-tgcc40).
func TestMergeQueueSeatPresubmitCommandDecodes(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, json, want string }{
		{name: "the field decodes", json: `{"seat_presubmit_command":"make presubmit"}`, want: "make presubmit"},
		{name: "an empty object leaves it empty", json: `{}`, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mq MergeQueueConfig
			if err := json.Unmarshal([]byte(tc.json), &mq); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			if got := mq.SeatPresubmitCommand; got != tc.want {
				t.Fatalf("SeatPresubmitCommand = %q, want %q", got, tc.want)
			}
		})
	}
}
