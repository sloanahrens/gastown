package resourcesampler

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/session"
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

// podOOMRecord is the sandbox record a dead pod's seat row is written from.
func podOOMRecord() session.SandboxRecord {
	return session.SandboxRecord{Session: "gt-sbx-nux", Rig: "gastown", Polecat: "nux",
		WorkBead: "gt-7l5fbu", CreatedAt: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)}
}

// TestRecordPodOOM shows a killed pod's seat end row and every refusal writing
// none: the parser's, a record seatFromRecord refuses, an empty town root and
// an append that fails. A pod that was not killed writes no file, no error.
func TestRecordPodOOM(t *testing.T) {
	t.Parallel()
	oom := `{"name":"agent","state":{"terminated":{"reason":"OOMKilled","finishedAt":"2026-12-07T10:00:00Z"}}}`
	seat := map[string]any{"v": float64(1), "bead": "gt-7l5fbu", "rig": "gastown", "polecat": "nux",
		"sandbox": "gt-sbx-nux", "started_at": "2026-12-07T09:00:00Z", "ended_at": "2026-12-07T10:00:00Z",
		"peak_mem_bytes": float64(1 << 32), "mem_limit_bytes": float64(1 << 32), "peak_cpu_pct": nil,
		"oom_kills": float64(1), "source": "pod-oom"}
	brokenRoot := filepath.Join(t.TempDir(), "town")
	if err := os.WriteFile(brokenRoot, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		town    string // "" is a fresh town; "-" the empty root, "!" the broken one
		rec     session.SandboxRecord
		pod     []byte
		want    string         // a refusal substring
		wantRow map[string]any // nil: no row
	}{
		{name: "a killed pod writes the seat end row", rec: podOOMRecord(), pod: agentPod(oom, "4Gi"), wantRow: seat},
		{name: "a pod with no readable limit", rec: podOOMRecord(), pod: agentPod(oom, "4GB"),
			wantRow: map[string]any{"mem_limit_bytes": nil, "peak_mem_bytes": float64(0)}},
		{name: "a pod not killed", rec: podOOMRecord(), pod: agentPod(`{"name":"agent","state":{"running":{}}}`, "4Gi")},
		{name: "the parser's refusal", rec: podOOMRecord(), pod: []byte("no"), want: "decode pod"},
		{name: "a record seatFromRecord refuses", rec: session.SandboxRecord{Session: "Gt_Sbx"},
			pod: agentPod(oom, "4Gi"), want: "is not a sandbox name"},
		{name: "an empty town root", town: "-", rec: podOOMRecord(), pod: agentPod(oom, "4Gi"), want: "town root is empty"},
		{name: "a failed append", town: "!", rec: podOOMRecord(), pod: agentPod(oom, "4Gi"), want: "rows directory"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			switch tc.town {
			case "-":
				town = ""
			case "!":
				town = brokenRoot
			}
			wrote, err := RecordPodOOM(town, tc.rec, tc.pod)
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("RecordPodOOM = %v, want %q", err, tc.want)
			}
			if tc.want == "" && err != nil {
				t.Fatalf("RecordPodOOM: %v", err)
			}
			var lines []string
			if town != "" && tc.town != "!" {
				lines = peakLines(t, town)
			}
			if wrote != (tc.wantRow != nil) || tc.wantRow == nil && len(lines) != 0 {
				t.Fatalf("wrote = %v with %v, want a row: %v", wrote, lines, tc.wantRow != nil)
			}
			if tc.wantRow == nil {
				return
			}
			if len(lines) != 1 {
				t.Fatalf("%d lines, want one", len(lines))
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
				t.Fatalf("the line is not a JSON object: %v", err)
			}
			for key, want := range tc.wantRow {
				if got[key] != want {
					t.Errorf("%s = %v, want %v", key, got[key], want)
				}
			}
		})
	}
}
