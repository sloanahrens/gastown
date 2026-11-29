package imagelog

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/forgejo"
)

// TestAppendRun: one run's record is appended once; a failed record or append is an error naming the run, and appends nothing.
func TestAppendRun(t *testing.T) {
	t.Parallel()
	const log = `2026-11-27T18:00:00Z #0 building with "default" instance
2026-11-27T18:00:02Z #1 [1/1] RUN go build ./cmd/mango
2026-11-27T18:00:04Z #1 DONE 2s
2026-11-27T18:00:06Z #2 naming to forgejo:3000/bot-registry/mango:green-abc 0.0s done`
	jobs := []forgejo.ActionRunJob{{ID: 311, RunID: 91, Name: "images"}}
	run := Record{RunID: 91, Commit: "4ea73ad4", Status: "success", Started: time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)}
	base := errors.New("refused")

	t.Run("one run's record is appended once", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		if err := AppendRun(context.Background(), &jobLogSource{jobs: jobs, log: log}, l, "gastownhall", "gastown", run); err != nil {
			t.Fatalf("AppendRun: %v", err)
		}
		want := run
		want.Layers = []Image{{Name: "mango", Layers: []Layer{{Step: Step{Key: "#1", Instruction: "RUN go build ./cmd/mango", Seconds: 2}, Rebuilt: RebuiltFirst}}}}
		want.Times, want.BuildTimes = Times{Total: 6 * time.Second}, []BuildTime{{Image: "mango", Time: 4 * time.Second}}
		if data, err := os.ReadFile(l.path); err != nil || !bytes.Equal(data, want.Line()) {
			t.Errorf("ledger = %q (%v), want the one record %q", data, err, want.Line())
		}
	})

	for _, tc := range []struct {
		name        string
		src         *jobLogSource
		refuseWrite bool
	}{
		{"record refused", &jobLogSource{jobs: jobs, logErr: base}, false},
		{"append refused", &jobLogSource{jobs: jobs, log: log}, true},
	} {
		t.Run("a failed record or append returns an error and appends nothing: "+tc.name, func(t *testing.T) {
			t.Parallel()
			l, _ := newTestLedger(t)
			prior := Record{RunID: 1}
			if err := l.Append(prior); err != nil {
				t.Fatalf("Append(prior): %v", err)
			}
			if tc.refuseWrite {
				l.write = func(*os.File, []byte) (int, error) { return 0, base }
			}
			err := AppendRun(context.Background(), tc.src, l, "gastownhall", "gastown", run)
			if err == nil || !strings.Contains(err.Error(), "run 91") || !errors.Is(err, base) {
				t.Errorf("AppendRun error = %v, want one naming run 91 and wrapping %v", err, base)
			}
			if data, rerr := os.ReadFile(l.path); rerr != nil || !bytes.Equal(data, prior.Line()) {
				t.Errorf("ledger = %q (%v) after a failed run, want it unchanged %q", data, rerr, prior.Line())
			}
		})
	}
}
