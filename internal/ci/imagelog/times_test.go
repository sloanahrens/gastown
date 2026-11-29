package imagelog_test

import (
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/ci/imagelog"
)

// TestJobTimes: lines 1, 5 and 8 have no stamp, so Total runs from line 2 to
// line 7 (11s) and BeforeBuild from line 2 to line 3, the first build (3s).
func TestJobTimes(t *testing.T) {
	t.Parallel()
	const log = `Run images job
2026-11-27T18:00:00.000000000Z ##[group]images
2026-11-27T18:00:03.000000000Z #0 building with "default" instance using docker driver
2026-11-27T18:00:04.000000000Z #2 naming to forgejo:3000/bot-registry/gastown-daemon:green-abc 0.0s done
continuation with no timestamp
2026-11-27T18:00:10.000000000Z #0 building with "default" instance using docker driver
2026-11-27T18:00:11.000000000Z #2 naming to forgejo:3000/bot-registry/gastown-daemon:green-def 0.0s done
##[endgroup]`
	got, err := imagelog.JobTimes(log)
	if err != nil {
		t.Fatalf("JobTimes: %v", err)
	}
	if want := (imagelog.Times{Total: 11 * time.Second, BeforeBuild: 3 * time.Second}); got != want {
		t.Errorf("JobTimes = %+v, want %+v", got, want)
	}
}

// TestJobTimesRefusesALogWithNoTimestamp: a log with no stamp says so.
func TestJobTimesRefusesALogWithNoTimestamp(t *testing.T) {
	t.Parallel()
	const log = `#0 building with "default" instance using docker driver
#2 naming to forgejo:3000/bot-registry/gastown-daemon:green-abc 0.0s done`
	_, err := imagelog.JobTimes(log)
	if want := "the log has no readable timestamp"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("JobTimes error = %v, want one containing %q", err, want)
	}
}

// TestJobTimesRefusesALogWithNoBuild: a log with no build line is an error.
func TestJobTimesRefusesALogWithNoBuild(t *testing.T) {
	t.Parallel()
	if _, err := imagelog.JobTimes("2026-11-27T18:00:00.000000000Z ##[group]images"); err == nil {
		t.Error("JobTimes returned no error for a log with no build")
	}
}

// TestJobTimesRefusesAFirstBuildLineWithNoTimestamp: line 2 starts the first
// build with no stamp, so the error names line 2.
func TestJobTimesRefusesAFirstBuildLineWithNoTimestamp(t *testing.T) {
	t.Parallel()
	const log = `2026-11-27T18:00:00.000000000Z ##[group]images
#0 building with "default" instance using docker driver
2026-11-27T18:00:02.000000000Z #2 naming to forgejo:3000/bot-registry/gastown-daemon:green-abc 0.0s done`
	_, err := imagelog.JobTimes(log)
	if want := "line 2"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("JobTimes error = %v, want one containing %q", err, want)
	}
}
