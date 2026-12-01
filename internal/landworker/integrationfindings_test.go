package landworker

import (
	"errors"
	"slices"
	"testing"
)

func TestIntegrationFindingsPerFail(t *testing.T) {
	t.Parallel()
	log := "landed-test: FAIL a TestA\nlanded-test: PASS a TestOK\nlanded-test: FAIL b TestB\nlanded-test: FAIL a TestA\n"
	got := IntegrationFindings("gastown", "c0ffee", log, nil)
	want := []IntegrationFinding{
		{"post-land integration red: gastown a TestA", "commit c0ffee: a TestA failed in the landed integration run"},
		{"post-land integration red: gastown b TestB", "commit c0ffee: b TestB failed in the landed integration run"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("IntegrationFindings = %+v; want %+v", got, want)
	}
}

func TestIntegrationFindingsSameTestOtherPackage(t *testing.T) {
	t.Parallel()
	got := IntegrationFindings("gastown", "c0ffee", "landed-test: FAIL a TestA\nlanded-test: FAIL b TestA\n", nil)
	if len(got) != 2 || got[0].Title != "post-land integration red: gastown a TestA" || got[1].Title != "post-land integration red: gastown b TestA" {
		t.Fatalf("IntegrationFindings titles = %+v; want one finding per package", got)
	}
}

func TestIntegrationFindingsNoTestNamed(t *testing.T) {
	t.Parallel()
	const title = "post-land integration red: gastown (no test named)"
	tests := []struct {
		name    string
		log     string
		readErr error
		detail  string
	}{
		{"a read error wins over a FAIL", "landed-test: FAIL a TestA", errors.New("open log: permission denied"), "commit c0ffee: log could not be read: open log: permission denied"},
		{"a parse error gives no FAIL finding", "landed-test: FAIL a TestA\nlanded-test: SKIPPED a TestB", nil, "commit c0ffee: log could not be parsed: line 2: outcome is not PASS, FAIL or SKIP"},
		{"a log with no FAIL line", "landed-test: PASS a TestA\nlanded-test: SKIP a TestB", nil, "commit c0ffee: log has no FAIL line"},
		{"an empty log", "", nil, "commit c0ffee: log has no FAIL line"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := IntegrationFindings("gastown", "c0ffee", tt.log, tt.readErr)
			if want := []IntegrationFinding{{title, tt.detail}}; !slices.Equal(got, want) {
				t.Fatalf("IntegrationFindings = %+v; want %+v", got, want)
			}
		})
	}
}
