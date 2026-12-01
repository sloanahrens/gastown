package presubmit

import (
	"slices"
	"strings"
	"testing"
)

// TestLandedOutcomeFormat checks each outcome's line parses back with and without
// a Forgejo timestamp (gt-jcfpgh).
func TestLandedOutcomeFormat(t *testing.T) {
	t.Parallel()
	for _, o := range []LandedOutcome{{"PASS", "internal/presubmit", "TestA"}, {"FAIL", ".", "Test"}, {"SKIP", "a", "TestB"}} {
		line := FormatLandedOutcome(o)
		for _, log := range []string{line, "2026-12-01T15:48:13.9997220Z " + line} {
			if got, err := ParseLandedOutcomes(log); err != nil || !slices.Equal(got, []LandedOutcome{o}) {
				t.Fatalf("ParseLandedOutcomes(%q) = %+v, %v; want %+v", log, got, err, o)
			}
		}
	}
}

// TestLandedOutcomeParse holds one row per parser rule. An error row names its
// line and does not echo the bad line (gt-jcfpgh).
func TestLandedOutcomeParse(t *testing.T) {
	t.Parallel()
	const stamp = "2026-12-01T15:48:13.9997220Z "
	tests := []struct {
		name    string
		log     string
		want    []LandedOutcome
		wantErr string // substring of the error, which names the line
		bad     string // the malformed line the error must not echo
	}{
		{"marker lines are read in order", "landed-test: PASS a TestA\nlanded-test: SKIP . Test\n", []LandedOutcome{{"PASS", "a", "TestA"}, {"SKIP", ".", "Test"}}, "", ""},
		{"a marker after one timestamp is read", stamp + "landed-test: FAIL a TestA", []LandedOutcome{{"FAIL", "a", "TestA"}}, "", ""},
		{"a marker inside other text is ignored", "    out landed-test: PASS a TestA", nil, "", ""},
		{"a marker after two fields is ignored", stamp + "x landed-test: PASS a TestA", nil, "", ""},
		{"a marker after a non-timestamp field is ignored", "node landed-test: PASS a TestA", nil, "", ""},
		{"an indented marker is ignored", "    landed-test: PASS a TestA", nil, "", ""},
		{"an outcome other than PASS, FAIL or SKIP is an error", "landed-test: PASS a TestA\nlanded-test: SKIPPED a TestB", nil, "line 2: outcome", "landed-test: SKIPPED a TestB"},
		{"a marker with too few fields is an error", "landed-test: PASS a", nil, "line 1: want exactly 3", "landed-test: PASS a"},
		{"a marker with a fourth field is an error", "landed-test: PASS a TestA extra", nil, "line 1: want exactly 3", "landed-test: PASS a TestA extra"},
		{"a package dir with a leading slash is an error", "landed-test: PASS /abs TestA", nil, "line 1: package dir", "landed-test: PASS /abs TestA"},
		{"a package dir with a .. element is an error", "landed-test: PASS a/../b TestA", nil, "line 1: package dir", "landed-test: PASS a/../b TestA"},
		{"a test name without the Test prefix is an error", "landed-test: PASS a Check", nil, "line 1: test name", "landed-test: PASS a Check"},
		{"a test name with a lower-case rune after Test is an error", "landed-test: PASS a Testa", nil, "line 1: test name", "landed-test: PASS a Testa"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseLandedOutcomes(tt.log)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || strings.Contains(err.Error(), tt.bad) {
					t.Fatalf("ParseLandedOutcomes error = %v, want one naming %q and not echoing %q", err, tt.wantErr, tt.bad)
				}
				return
			}
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("ParseLandedOutcomes = %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}
