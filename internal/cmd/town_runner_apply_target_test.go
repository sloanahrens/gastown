package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

// runnerApplyTestID is the request id the test's stamp and random digits mint.
const runnerApplyTestID = "20261218T013800Z-01020304"

// runnerApplyUnparseable is an answer file the deployer is still writing.
const runnerApplyUnparseable = "{not json"

// closeBuffer is the request file the fake create hands back: it keeps what the
// writer wrote, and Close has nothing to do.
type closeBuffer struct{ bytes.Buffer }

func (*closeBuffer) Close() error { return nil }

// TestRunnerApplyTarget: Apply writes one apply request for the plan and returns
// nil only for an applied answer. Every other answer, an answer that names
// another request or cannot be read, and a bound that ends with no answer are
// errors; an answer that does not parse yet is read again until the bound. A
// seam that fails stops Apply before it writes or reads, and a cancelled context
// writes the request but reads no answer. The clock is a fake, so no row sleeps.
func TestRunnerApplyTarget(t *testing.T) {
	t.Parallel()
	answer := func(id, status, detail string) string {
		return fmt.Sprintf(`{"id":%q,"status":%q,"detail":%q}`, id, status, detail)
	}
	tests := []struct {
		name      string
		answer    string                   // the answer file the reader returns; empty means none yet
		readErr   error                    // the reader's error in place of an answer
		wantErr   []string                 // substrings of the error; nil means Apply returns nil
		fail      func(*runnerApplyTarget) // breaks one seam of the healthy target; nil keeps it healthy
		cancelled bool                     // Apply runs under a context that is already cancelled
	}{
		{"applied", answer(runnerApplyTestID, "applied", ""), nil, nil, nil, false},
		{"refused with detail", answer(runnerApplyTestID, "refused", "the plan is not approved"), nil, []string{"refused", "the plan is not approved"}, nil, false},
		{"failed with detail", answer(runnerApplyTestID, "failed", "the apply failed"), nil, []string{"failed", "the apply failed"}, nil, false},
		{"proposed", answer(runnerApplyTestID, "proposed", "proposal awaits approval"), nil, []string{"proposed", "awaits approval"}, nil, false},
		{"unparseable", runnerApplyUnparseable, nil, []string{runnerApplyTestID, "does not parse"}, nil, false},
		{"another request's answer", answer("20261218T013900Z-0a0b0c0d", "applied", ""), nil, []string{runnerApplyTestID}, nil, false},
		{"unreadable answer", "", errors.New("permission denied"), []string{runnerApplyTestID, "permission denied"}, nil, false},
		{"bound ends with no answer", "", nil, []string{runnerApplyTestID, "no answer"}, nil, false},
		{"random reader fails", "", nil, []string{"entropy unavailable"}, func(tg *runnerApplyTarget) {
			tg.request.random = iotest.ErrReader(errors.New("entropy unavailable"))
		}, false},
		{"marshal fails", "", nil, []string{runnerApplyTestID, "encoder refused"}, func(tg *runnerApplyTarget) {
			tg.request.marshal = func(any) ([]byte, error) { return nil, errors.New("encoder refused") }
		}, false},
		{"create fails", "", nil, []string{"inbox is read-only"}, func(tg *runnerApplyTarget) {
			tg.request.create = func(string, fs.FileMode) (io.WriteCloser, error) {
				return nil, errors.New("inbox is read-only")
			}
		}, false},
		{"cancelled context", "", nil, []string{"context canceled"}, nil, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const plan = "2026-12-18-runner"
			stamp := time.Date(2026, 12, 18, 1, 38, 0, 0, time.UTC)
			written := map[string]*closeBuffer{}
			var reads []string
			clock := &rollClock{now: stamp}
			target := runnerApplyTarget{
				plan:    plan,
				inbox:   "/town/deployer/inbox",
				answers: "/town/deployer/answers",
				request: townDeployerRequestEnv{
					now:     func() time.Time { return stamp },
					random:  bytes.NewReader([]byte{1, 2, 3, 4}),
					marshal: json.Marshal,
					create: func(name string, _ fs.FileMode) (io.WriteCloser, error) {
						f := &closeBuffer{}
						written[name] = f
						return f, nil
					},
					chmod:  func(string, fs.FileMode) error { return nil },
					remove: func(string) error { return nil },
				},
				read: func(name string) ([]byte, error) {
					reads = append(reads, name)
					switch {
					case tc.readErr != nil:
						return nil, tc.readErr
					case tc.answer != "":
						return []byte(tc.answer), nil
					}
					return nil, fs.ErrNotExist
				},
				clock: clock,
			}
			if tc.fail != nil {
				tc.fail(&target)
			}
			ctx := context.Background()
			if tc.cancelled {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}

			err := target.Apply(ctx)

			if tc.wantErr == nil && err != nil {
				t.Fatalf("Apply = %v, want nil for this answer", err)
			}
			if tc.wantErr != nil && err == nil {
				t.Fatalf("Apply = nil, want an error carrying %q", tc.wantErr)
			}
			for _, want := range tc.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Apply = %v, want it to carry %q", err, want)
				}
			}

			requestPath := filepath.Join(target.inbox, runnerApplyTestID+".json")
			if tc.fail != nil {
				if len(written) != 0 || len(reads) != 0 {
					t.Errorf("wrote %d request files and read %d answers, want none", len(written), len(reads))
				}
				return
			}
			if len(written) != 1 || written[requestPath] == nil {
				t.Fatalf("wrote %d request files, want one at %s", len(written), requestPath)
			}
			var req townDeployerRequestFile
			if err := json.Unmarshal(written[requestPath].Bytes(), &req); err != nil {
				t.Fatalf("the request does not parse: %v", err)
			}
			if want := (townDeployerRequestFile{ID: runnerApplyTestID, Kind: "apply", Plan: plan}); req != want {
				t.Errorf("request = %+v, want %+v", req, want)
			}
			if tc.cancelled {
				if len(reads) != 0 {
					t.Errorf("read %d answers under a cancelled context, want none", len(reads))
				}
				return
			}

			answerPath := filepath.Join(target.answers, runnerApplyTestID+".json")
			if len(reads) == 0 {
				t.Fatal("no answer was read")
			}
			for _, r := range reads {
				if r != answerPath {
					t.Errorf("read %s, want only the answer %s", r, answerPath)
				}
			}
			// Only an answer that never comes, or never parses, waits out the bound.
			var wantWait time.Duration
			if tc.readErr == nil && (tc.answer == "" || tc.answer == runnerApplyUnparseable) {
				wantWait = runnerApplyBound
			}
			if got := clock.now.Sub(stamp); got != wantWait {
				t.Errorf("waited %s, want %s", got, wantWait)
			}
		})
	}
}
