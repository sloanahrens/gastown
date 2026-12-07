package resourcesampler

import (
	"strings"
	"testing"
	"time"
)

func agentPod(status, memory string) []byte {
	return []byte(`{"spec":{"containers":[{"name":"agent","resources":{"limits":{"memory":"` + memory + `"}}}]},"status":{"containerStatuses":[` + status + `]}}`)
}
func TestPodAgentOOM(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	limit := int64(4294967296)
	oom := `{"reason":"OOMKilled","finishedAt":"2026-12-07T10:00:00Z"}`
	tests := []struct {
		name       string
		pod        []byte
		wantKilled bool
		wantAt     time.Time
		wantLimit  *int64
		wantErr    string
	}{
		{name: "OOMKilled under state, 4Gi", pod: agentPod(`{"name":"agent","state":{"terminated":`+oom+`}}`, "4Gi"), wantKilled: true, wantAt: at, wantLimit: &limit},
		{name: "OOMKilled under lastState, 4Gi", pod: agentPod(`{"name":"agent","lastState":{"terminated":`+oom+`}}`, "4Gi"), wantKilled: true, wantAt: at, wantLimit: &limit},
		{name: "ended for another reason", pod: agentPod(`{"name":"agent","state":{"terminated":{"reason":"Error","finishedAt":"2026-12-07T10:00:00Z"}}}`, "4Gi")},
		{name: "running", pod: agentPod(`{"name":"agent","state":{"running":{}}}`, "4Gi")},
		{name: "no agent status", pod: agentPod(`{"name":"sidecar","state":{"running":{}}}`, "4Gi")},
		{name: "unreadable limit", pod: agentPod(`{"name":"agent","state":{"terminated":`+oom+`}}`, "4GB"), wantKilled: true, wantAt: at},
		{name: "not JSON", pod: []byte(`no`), wantErr: "decode pod"},
		{name: "empty finishedAt", pod: agentPod(`{"name":"agent","state":{"terminated":{"reason":"OOMKilled","finishedAt":""}}}`, "4Gi"), wantErr: "no finishedAt"},
		{name: "unparsable finishedAt", pod: agentPod(`{"name":"agent","state":{"terminated":{"reason":"OOMKilled","finishedAt":"soon"}}}`, "4Gi"), wantErr: "finished at"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			killed, gotAt, gotLimit, err := podAgentOOM(tc.pod)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want it to say %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("podAgentOOM: %v", err)
			}
			if killed != tc.wantKilled {
				t.Errorf("killed = %v, want %v", killed, tc.wantKilled)
			}
			if !gotAt.Equal(tc.wantAt) {
				t.Errorf("finishedAt = %v, want %v", gotAt, tc.wantAt)
			}
			if (gotLimit == nil) != (tc.wantLimit == nil) || gotLimit != nil && *gotLimit != *tc.wantLimit {
				t.Errorf("limit = %v, want %v", gotLimit, tc.wantLimit)
			}
		})
	}
}
