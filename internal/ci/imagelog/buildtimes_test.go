package imagelog_test

import (
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/ci/imagelog"
)

// TestBuildTimes: each time ends at its own last stamped DONE line, not at the next build's start or an unstamped DONE.
func TestBuildTimes(t *testing.T) {
	t.Parallel()
	const log = `2026-11-27T18:00:00.000000000Z #0 building with "default" instance using docker driver
2026-11-27T18:00:01.000000000Z #9 naming to forgejo:3000/bot-registry/gastown-server:green-abc 0.0s done
2026-11-27T18:00:05.000000000Z #9 DONE 2.0s
#9 DONE 9.0s
2026-11-27T18:00:10.000000000Z #0 building with "default" instance using docker driver
2026-11-27T18:00:11.000000000Z #3 naming to forgejo:3000/bot-registry/gastown-daemon:green-def 0.0s done
2026-11-27T18:00:16.000000000Z #3 DONE 1.0s`
	got, err := imagelog.BuildTimes(log)
	if err != nil {
		t.Fatalf("BuildTimes: %v", err)
	}
	if len(got) != 2 || got[0] != (imagelog.BuildTime{Image: "gastown-server", Time: 5 * time.Second}) || got[1] != (imagelog.BuildTime{Image: "gastown-daemon", Time: 6 * time.Second}) {
		t.Errorf("BuildTimes = %+v, want gastown-server 5s then gastown-daemon 6s", got)
	}
}

// TestBuildTimesRefusesABlockWithNoTime: each row fails for one reason and the error says which image.
func TestBuildTimesRefusesABlockWithNoTime(t *testing.T) {
	t.Parallel()
	const head = `2026-11-27T18:00:00.000000000Z #0 building with "default" instance using docker driver
2026-11-27T18:00:01.000000000Z #3 naming to forgejo:3000/bot-registry/gastown-daemon:green 0.0s done`
	for _, tc := range []struct{ name, log, want string }{
		{"log with no build", "2026-11-27T18:00:00.000000000Z ##[group]images", "no image build"},
		{"block with no DONE line", head + "\n2026-11-27T18:00:04.000000000Z #3 CACHED", "gastown-daemon"},
		{"DONE line with no stamp", head + "\n#3 DONE 1.0s", "gastown-daemon"},
		{"first line with no stamp", strings.TrimPrefix(head, "2026-11-27T18:00:00.000000000Z ") + "\n2026-11-27T18:00:04.000000000Z #3 DONE 1.0s", "gastown-daemon"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := imagelog.BuildTimes(tc.log)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("BuildTimes error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}
