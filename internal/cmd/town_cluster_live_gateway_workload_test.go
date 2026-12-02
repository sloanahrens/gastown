package cmd

import (
	"strings"
	"testing"
)

// TestLiveGatewayWorkload holds liveGatewayReplicas and liveGatewayMaxConcurrent
// to the values they read, the zero an absent command or flag answers, and each
// shape they refuse.
func TestLiveGatewayWorkload(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, live string
		read       func(map[string]any) (int, error)
		want       int
		wantErr    string
	}{
		{name: "the fixture replicas count is read", live: `{"spec":{"replicas":1}}`, read: liveGatewayReplicas, want: 1},
		{name: "a count that is not a number is refused", live: `{"spec":{"replicas":"1"}}`, read: liveGatewayReplicas, wantErr: "not a whole pod count"},
		{name: "a fractional count is refused", live: `{"spec":{"replicas":1.5}}`, read: liveGatewayReplicas, wantErr: "not a whole pod count"},
		{name: "a count above the maximum is refused", live: `{"spec":{"replicas":3}}`, read: liveGatewayReplicas, wantErr: "above the 2 a render runs"},
		{name: "a negative count is refused", live: `{"spec":{"replicas":-1}}`, read: liveGatewayReplicas, wantErr: "not a whole pod count"},
		{name: "a missing spec is refused", live: `{}`, read: liveGatewayReplicas, wantErr: "not a whole pod count"},
		{name: "a missing replicas field is refused", live: `{"spec":{}}`, read: liveGatewayReplicas, wantErr: "not a whole pod count"},
		{name: "the fixture max-concurrent is read", live: `{"command":["bdgw","serve","--max-concurrent","32"]}`, read: liveGatewayMaxConcurrent, want: 32},
		{name: "an absent command answers zero", live: `{}`, read: liveGatewayMaxConcurrent},
		{name: "an absent flag answers zero", live: `{"command":["bdgw","serve"]}`, read: liveGatewayMaxConcurrent},
		{name: "a command that is not a list is refused", live: `{"command":"bdgw"}`, read: liveGatewayMaxConcurrent, wantErr: "command is not a list"},
		{name: "an entry that is not a string is refused", live: `{"command":["bdgw",7]}`, read: liveGatewayMaxConcurrent, wantErr: "command[1] is not a string"},
		{name: "a missing value after the flag is refused", live: `{"command":["bdgw","--max-concurrent"]}`, read: liveGatewayMaxConcurrent, wantErr: "no value after --max-concurrent"},
		{name: "a non-numeric value is refused", live: `{"command":["bdgw","--max-concurrent","lots"]}`, read: liveGatewayMaxConcurrent, wantErr: "--max-concurrent value is not a whole number"},
		{name: "the equals form is refused", live: `{"command":["bdgw","--max-concurrent=32"]}`, read: liveGatewayMaxConcurrent, wantErr: "writes --max-concurrent in one entry"},
		{name: "a non-string entry after the flag is refused", live: `{"command":["bdgw","--max-concurrent","32",7]}`, read: liveGatewayMaxConcurrent, wantErr: "command[3] is not a string"},
		{name: "a duplicate flag is refused", live: `{"command":["bdgw","--max-concurrent","32","--max-concurrent","64"]}`, read: liveGatewayMaxConcurrent, wantErr: "carries --max-concurrent more than once"},
		{name: "a negative value is refused", live: `{"command":["bdgw","--max-concurrent","-1"]}`, read: liveGatewayMaxConcurrent, wantErr: "--max-concurrent value is negative"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.read(liveDecoded(t, tc.live))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || got != 0 {
					t.Fatalf("read() = %d, %v; want an error containing %q", got, err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("read() = %d, %v; want %d, no error", got, err, tc.want)
			}
		})
	}
}
