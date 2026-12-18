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
	"time"
)

// runnerApplyTestID is the request id the test's stamp and random digits mint.
const runnerApplyTestID = "20261218T013800Z-01020304"

// closeBuffer is the request file the fake create hands back: it keeps what the
// writer wrote, and Close has nothing to do.
type closeBuffer struct{ bytes.Buffer }

func (*closeBuffer) Close() error { return nil }

// TestRunnerApplyTarget: Apply writes one apply request for the plan and returns
// nil only for an applied answer. Every other answer, an answer that does not
// parse, names another request or cannot be read, and a bound that ends with no
// answer are errors. The clock is a fake, so no row sleeps.
func TestRunnerApplyTarget(t *testing.T) {
	t.Parallel()
	answer := func(id, status, detail string) string {
		return fmt.Sprintf(`{"id":%q,"status":%q,"detail":%q}`, id, status, detail)
	}
	tests := []struct {
		name    string
		answer  string   // the answer file the reader returns; empty means none yet
		readErr error    // the reader's error in place of an answer
		wantErr []string // substrings of the error; nil means Apply returns nil
	}{
		{"applied", answer(runnerApplyTestID, "applied", ""), nil, nil},
		{"refused with detail", answer(runnerApplyTestID, "refused", "the plan is not approved"), nil, []string{"refused", "the plan is not approved"}},
		{"failed with detail", answer(runnerApplyTestID, "failed", "the apply failed"), nil, []string{"failed", "the apply failed"}},
		{"proposed", answer(runnerApplyTestID, "proposed", "proposal awaits approval"), nil, []string{"proposed", "awaits approval"}},
		{"unparseable", "{not json", nil, []string{runnerApplyTestID}},
		{"another request's answer", answer("20261218T013900Z-0a0b0c0d", "applied", ""), nil, []string{runnerApplyTestID}},
		{"unreadable answer", "", errors.New("permission denied"), []string{runnerApplyTestID, "permission denied"}},
		{"bound ends with no answer", "", nil, []string{runnerApplyTestID, "no answer"}},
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
					now:    func() time.Time { return stamp },
					random: bytes.NewReader([]byte{1, 2, 3, 4}),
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

			err := target.Apply(context.Background())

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

			answerPath := filepath.Join(target.answers, runnerApplyTestID+".json")
			if len(reads) == 0 {
				t.Fatal("no answer was read")
			}
			for _, r := range reads {
				if r != answerPath {
					t.Errorf("read %s, want only the answer %s", r, answerPath)
				}
			}
			if tc.answer == "" && tc.readErr == nil {
				if got := clock.now.Sub(stamp); got != runnerApplyBound {
					t.Errorf("waited %s, want the bound %s", got, runnerApplyBound)
				}
			}
		})
	}
}
