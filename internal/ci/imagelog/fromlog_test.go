package imagelog_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/ci/imagelog"
)

// TestRecordFromLog: a good log's record has its layers and times; a failed run keeps them.
func TestRecordFromLog(t *testing.T) {
	t.Parallel()
	const log = `2026-11-27T18:00:00Z ##[group]images
2026-11-27T18:00:03Z #0 building with "default" instance using docker driver
2026-11-27T18:00:04Z #1 [build 1/1] RUN go build ./cmd/mango
2026-11-27T18:00:06Z #1 DONE 2s
2026-11-27T18:00:08Z #2 naming to forgejo:3000/bot-registry/mango:green-abc 0.0s done`
	started := time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)
	layers := []imagelog.Image{{Name: "mango", Layers: []imagelog.Layer{{Step: imagelog.Step{Stage: "build", Key: "#1", Instruction: "RUN go build ./cmd/mango", Seconds: 2}, Rebuilt: imagelog.RebuiltFirst}}}}
	for _, status := range []string{"success", "failure"} {
		got, err := imagelog.FromLog(imagelog.Record{RunID: 8123, Commit: "4ea73ad4", Status: status, Started: started}, log)
		want := imagelog.Record{RunID: 8123, Commit: "4ea73ad4", Status: status, Started: started, Layers: layers,
			Times: imagelog.Times{Total: 8 * time.Second, BeforeBuild: 3 * time.Second}, BuildTimes: []imagelog.BuildTime{{Image: "mango", Time: 3 * time.Second}}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("FromLog(%s) = %+v, %v; want %+v", status, got, err, want)
		}
	}
}

// TestRecordFromLogRefuses: a log a parser refuses gives the run's record with that parser's error text and no layers or times.
func TestRecordFromLogRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, log, want string }{
		{"layers", "2026-11-27T18:00:00Z ##[group]images\n2026-11-27T18:00:01Z #0 building with \"default\" instance\n2026-11-27T18:00:02Z #1 [internal] load build definition\n2026-11-27T18:00:02Z #1 DONE 0.0s\n2026-11-27T18:00:03Z #2 naming to forgejo:3000/bot-registry/gastown-daemon:green-abc 0.0s done", "has no layer step"},
		{"job times", "2026-11-27T18:00:00Z ##[group]images\n#0 building with \"default\" instance\n2026-11-27T18:00:02Z #1 [1/1] RUN true\n2026-11-27T18:00:02Z #1 DONE 2s\n2026-11-27T18:00:03Z #2 naming to forgejo:3000/bot-registry/gastown-daemon:green-abc 0.0s done", "the first build's line has no readable timestamp"},
		{"build times", "2026-11-27T18:00:00Z ##[group]images\n2026-11-27T18:00:01Z #0 building with \"default\" instance\n2026-11-27T18:00:02Z #1 [1/1] RUN true\n#1 DONE 2s\n2026-11-27T18:00:03Z #2 naming to forgejo:3000/bot-registry/gastown-daemon:green-abc 0.0s done", "has no DONE line with a readable timestamp"},
	} {
		rec, err := imagelog.FromLog(imagelog.Record{RunID: 8124, Status: "failure"}, tc.log)
		if err != nil || !strings.Contains(rec.Error, tc.want) || rec.RunID != 8124 || rec.Status != "failure" ||
			rec.Layers != nil || !reflect.DeepEqual(rec.Times, imagelog.Times{}) || rec.BuildTimes != nil {
			t.Errorf("%s: FromLog = %+v, %v; want a nil error and a record whose Error contains %q with no layers or times", tc.name, rec, err, tc.want)
		}
	}
}
