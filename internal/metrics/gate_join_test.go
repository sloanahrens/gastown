package metrics

import (
	"slices"
	"testing"
)

func TestParseGate(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		text, verdict string
		seconds       float64
		ok            bool
	}{
		"Forgejo form":    {"pass (ci exit 0 1m30s)", "pass", 90, true},
		"local form":      {"pass (lint exit 0 16s, gate exit 0 1m44s)", "pass", 120, true},
		"failed step":     {"fail (gate exit 1 2m3s)", "fail", 123, true},
		"empty text":      {"", "", 0, false},
		"no verdict word": {"ok (ci exit 0 1m30s)", "", 0, false},
		"no parentheses":  {"pass", "", 0, false},
		"bad duration":    {"fail (lint exit 0 16s, gate exit 1 12x)", "", 0, false},
		"malformed entry": {"pass (ci 0 1m30s)", "", 0, false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if v, s, ok := parseGate(tc.text); v != tc.verdict || s != tc.seconds || ok != tc.ok {
				t.Errorf("parseGate(%q) = (%q, %v, %v), want (%q, %v, %v)", tc.text, v, s, ok, tc.verdict, tc.seconds, tc.ok)
			}
		})
	}
}

func TestJoinGateAppendsBothColumns(t *testing.T) {
	t.Parallel()
	inHeader := []string{"bead", "gate_result"}
	inRows := []Row{{"bead": "gt-a", "gate_result": "pass (lint exit 0 16s, gate exit 0 1m44s)"}, {"bead": "gt-b", "gate_result": "gate did not run: boom"}, {"bead": "gt-c"}}
	header, rows := JoinGate(inHeader, inRows)
	wantHeader := []string{"bead", "gate_result", "gate_verdict", "gate_s"}
	if !slices.Equal(header, wantHeader) || len(rows[0]) != 4 || rows[0]["gate_verdict"] != "pass" || rows[0]["gate_s"] != "120" ||
		len(rows[1]) != 4 || rows[1]["gate_verdict"] != "" || rows[1]["gate_s"] != "" ||
		len(rows[2]) != 3 || rows[2]["gate_verdict"] != "" || rows[2]["gate_s"] != "" {
		t.Fatalf("header %v rows %v, want %v with gt-a pass 120 and unparseable rows empty", header, rows, wantHeader)
	}
	if _, ok := inRows[0]["gate_verdict"]; ok || len(inHeader) != 2 || len(inRows[0]) != 2 {
		t.Errorf("JoinGate modified its input: header %v, row %v", inHeader, inRows[0])
	}
	againHeader, againRows := JoinGate(header, rows)
	if !slices.Equal(againHeader, wantHeader) || againRows[0]["gate_verdict"] != "pass" || againRows[0]["gate_s"] != "120" {
		t.Errorf("second call = header %v, row %v; want %v unchanged", againHeader, againRows[0], wantHeader)
	}
}

func TestJoinExplainOnlyColumnsIncludesGate(t *testing.T) {
	t.Parallel()
	if got := joinExplainOnlyColumns(); !slices.Contains(got, "gate_verdict") || !slices.Contains(got, "gate_s") {
		t.Errorf("joinExplainOnlyColumns() = %v, want gate_verdict and gate_s", got)
	}
}
