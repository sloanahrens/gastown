package hostprobe

import (
	"fmt"
	"testing"
	"time"
)

// macTestsWire is the mac_tests field as devops gt-mac-watch publishes it: a
// literal, so a renamed key fails here rather than drifting silently.
const macTestsWire = `"mac_tests":{"value":{"commit":"abc123","finished":"2026-12-31T10:00:00Z","failed":["pkg TestFail"],"skipped":["pkg TestSkip"],"missing":["pkg TestMiss"]},"err":""}`

// TestMacTestsReadsThePublishedWireText: the publisher's literal wire text
// decodes with its commit, finish time and test names.
func TestMacTestsReadsThePublishedWireText(t *testing.T) {
	t.Parallel()
	now := testAt()
	path := writeProbes(t, fmt.Sprintf(`{"v":3,"at":%q,%s}`, now.Format(time.RFC3339), macTestsWire))
	got, err := Read(path, now, 3*time.Minute)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got.MacTests == nil || got.MacTests.Err != "" {
		t.Fatalf("MacTests = %+v, want the reading the file carries with an empty err", got.MacTests)
	}
	v := got.MacTests.Value
	if v.Commit != "abc123" || len(v.Failed) != 1 || v.Failed[0] != "pkg TestFail" ||
		len(v.Skipped) != 1 || v.Skipped[0] != "pkg TestSkip" ||
		len(v.Missing) != 1 || v.Missing[0] != "pkg TestMiss" {
		t.Errorf("MacTests.Value = %+v, want the published fields", v)
	}
	want := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	if !v.Finished.Equal(want) {
		t.Errorf("MacTests.Value.Finished = %v, want %v", v.Finished, want)
	}
}

// TestMacTestsIsNilWhenTheFileHasNoKey: a version 3 file written before the
// field decodes with it nil, not a zero reading a caller could take for a run.
func TestMacTestsIsNilWhenTheFileHasNoKey(t *testing.T) {
	t.Parallel()
	now := testAt()
	path := writeProbes(t, fmt.Sprintf(`{"v":3,"at":%q,"mem_free_pct":{"value":94}}`, now.Format(time.RFC3339)))
	got, err := Read(path, now, 3*time.Minute)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got.MacTests != nil {
		t.Errorf("MacTests = %+v, want nil for a file without the key", *got.MacTests)
	}
}
