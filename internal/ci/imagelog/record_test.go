package imagelog_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/ci/imagelog"
)

// TestRecordLine: a finished run's record and a refused log's record each
// encode to exactly one JSON line that decodes back to the same values.
func TestRecordLine(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		rec  imagelog.Record
	}{
		{
			name: "a finished run",
			rec: imagelog.Record{
				RunID:   8123,
				Commit:  "4ea73ad4b3887a1c8f2ee6b7e2b6e7d1f0c9a8b7",
				Status:  "success",
				Started: started,
				Layers: []imagelog.Image{{
					Name: "gastown-server",
					Layers: []imagelog.Layer{
						{Step: imagelog.Step{Stage: "make-build", Key: "#6", Instruction: "RUN make build", Seconds: 2.5}, Rebuilt: imagelog.RebuiltFirst},
						{Step: imagelog.Step{Stage: "make-build", Key: "#7", Instruction: "RUN make test", Cached: true}},
					},
				}},
				Times:      imagelog.Times{Total: 11 * time.Second, BeforeBuild: 3 * time.Second},
				BuildTimes: []imagelog.BuildTime{{Image: "gastown-server", Time: 5 * time.Second}},
			},
		},
		{
			name: "a refused log",
			rec: imagelog.Record{
				RunID:   8124,
				Commit:  "66dd7da2a1b2c3d4e5f60718293a4b5c6d7e8f90",
				Status:  "failure",
				Started: started.Add(time.Minute),
				Error:   "imagelog: line 4: the build of gastown-daemon has no layer step",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			line := tc.rec.Line()
			if !bytes.HasSuffix(line, []byte("\n")) || bytes.Count(line, []byte("\n")) != 1 {
				t.Fatalf("Line = %q, want one line ending in a newline", line)
			}
			var got imagelog.Record
			if err := json.Unmarshal(line, &got); err != nil {
				t.Fatalf("decoding Line: %v", err)
			}
			if !reflect.DeepEqual(got, tc.rec) {
				t.Errorf("decoded = %+v, want %+v", got, tc.rec)
			}
		})
	}
}
