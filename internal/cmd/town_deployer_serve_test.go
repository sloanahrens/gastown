package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/clusterapproval"
	"github.com/steveyegge/gastown/internal/deployerinbox"
)

const (
	serveOlderID = "20261119T181450Z-0123abcd"
	serveNewerID = "20261119T181451Z-0123abcd"
	servePlan    = "2026-11-19-first"
)

// serveFakeSteps counts the plan steps Handle runs. Apply and rollback also reach a record that
// verifies at serveClock; any other call panics on the nil embedded interface.
type serveFakeSteps struct {
	deployerinbox.Steps
	calls       int
	planErr     error
	applyErr    error
	rollbackErr error
}

func (f *serveFakeSteps) Plan(_ context.Context, _ string) (clusterapproval.Plan, error) {
	f.calls++
	if f.planErr != nil {
		return clusterapproval.Plan{}, f.planErr
	}
	return clusterapproval.Plan{Cluster: clusterapproval.ClusterControl, SHA256: strings.Repeat("a1", 32), Phases: []string{"policy"}}, nil
}

func (f *serveFakeSteps) ReadPlan(context.Context, string) (clusterapproval.Plan, error) {
	return clusterapproval.Plan{Cluster: clusterapproval.ClusterControl, SHA256: strings.Repeat("a1", 32), Phases: []string{"policy"}}, nil
}

func (f *serveFakeSteps) WriteProposal(context.Context, string, []byte, string) error {
	return nil
}

func (f *serveFakeSteps) ReadRecord(context.Context, string) (clusterapproval.Record, error) {
	return clusterapproval.Record{Act: clusterapproval.ActApplyPlan, Cluster: clusterapproval.ClusterControl, PlanSHA256: strings.Repeat("a1", 32), ApprovedAt: serveClock().Add(-time.Minute), ExpiresAt: serveClock().Add(time.Minute)}, nil
}
func (f *serveFakeSteps) LiveVersions(context.Context, clusterapproval.Plan) (map[string]string, error) {
	return nil, nil
}
func (f *serveFakeSteps) Apply(context.Context, string, clusterapproval.Plan, map[string]string) error {
	return f.applyErr
}
func (f *serveFakeSteps) Rollback(context.Context, string, clusterapproval.Plan) error {
	return f.rollbackErr
}

// newServeTestDirs makes the inbox, the answers directory and <state>/done
// under the test's own temporary directory.
func newServeTestDirs(t *testing.T) (inbox, answers, state string) {
	t.Helper()
	root := t.TempDir()
	inbox, answers, state = filepath.Join(root, "inbox"), filepath.Join(root, "answers"), filepath.Join(root, "state")
	for _, dir := range []string{inbox, answers, filepath.Join(state, "done")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("making %s: %v", dir, err)
		}
	}
	return inbox, answers, state
}

func writeServeRequest(t *testing.T, inbox, id string) {
	t.Helper()
	data := `{"id":"` + id + `","kind":"plan","plan":"` + servePlan + `"}`
	if err := os.WriteFile(filepath.Join(inbox, id+".json"), []byte(data), 0o644); err != nil {
		t.Fatalf("writing the request %s: %v", id, err)
	}
}

// writeServeAnswer puts an answer file in place, as an earlier run that answered the request but
// failed to move it would have left it.
func writeServeAnswer(t *testing.T, answers, id string) string {
	t.Helper()
	path := filepath.Join(answers, id+".json")
	if err := os.WriteFile(path, []byte(`{"id":"`+id+`","status":"proposed"}`), 0o644); err != nil {
		t.Fatalf("writing the earlier answer: %v", err)
	}
	return path
}

func serveNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading %s: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestTownDeployerServeOnce(t *testing.T) {
	t.Parallel()

	t.Run("answers the oldest request and records it in done, leaving the inbox file", func(t *testing.T) {
		t.Parallel()
		inbox, answers, state := newServeTestDirs(t)
		writeServeRequest(t, inbox, serveOlderID)
		writeServeRequest(t, inbox, serveNewerID)
		steps := &serveFakeSteps{}
		var out bytes.Buffer
		env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: steps, now: serveClock, out: &out}

		if err := runTownDeployerServeIn(context.Background(), env); err != nil {
			t.Fatalf("runTownDeployerServeIn = %v", err)
		}
		if steps.calls != 1 {
			t.Errorf("the steps planned %d times, want 1", steps.calls)
		}
		if got := serveNames(t, inbox); !slices.Equal(got, []string{serveOlderID + ".json", serveNewerID + ".json"}) {
			t.Errorf("the inbox holds %v, want both requests where the operator wrote them", got)
		}
		if got := serveNames(t, filepath.Join(state, "done")); !slices.Equal(got, []string{serveOlderID + ".json"}) {
			t.Errorf("done holds %v, want only the older request's record", got)
		}
		if record, err := os.ReadFile(filepath.Join(state, "done", serveOlderID+".json")); err != nil || !bytes.Contains(record, []byte(`"id":"`+serveOlderID+`"`)) {
			t.Errorf("the record is %q (read: %v), want the request's own bytes", record, err)
		}
		wantOut := "id: " + serveOlderID + "\nstatus: proposed\nanswer: " + filepath.Join(answers, serveOlderID+".json") + "\n"
		if out.String() != wantOut {
			t.Errorf("the command printed %q, want %q", out.String(), wantOut)
		}

		// The older request now has a record: a second run takes the newer one and no step for the older.
		second := &serveFakeSteps{}
		env.steps = second
		if err := runTownDeployerServeIn(context.Background(), env); err != nil {
			t.Fatalf("the second run = %v", err)
		}
		if second.calls != 1 {
			t.Errorf("the second run ran %d steps, want 1 for the newer request alone", second.calls)
		}
		if got := serveNames(t, filepath.Join(state, "done")); !slices.Equal(got, []string{serveOlderID + ".json", serveNewerID + ".json"}) {
			t.Errorf("done holds %v, want a record for both requests", got)
		}

		data, err := os.ReadFile(filepath.Join(answers, serveOlderID+".json"))
		if err != nil {
			t.Fatalf("reading the answer: %v", err)
		}
		var answer deployerinbox.Answer
		if err := json.Unmarshal(data, &answer); err != nil {
			t.Fatalf("the answer does not parse: %v\n%s", err, data)
		}
		if answer.ID != serveOlderID || answer.Status != deployerinbox.StatusProposed {
			t.Errorf("the answer is %q %q, want %q proposed", answer.ID, answer.Status, serveOlderID)
		}
		if !answer.At.Equal(serveClock()) {
			t.Errorf("the answer is stamped %s, want the injected clock's %s", answer.At, serveClock())
		}
	})

	t.Run("an already answered request with no record is recorded in done and no step runs again", func(t *testing.T) {
		t.Parallel()
		inbox, answers, state := newServeTestDirs(t)
		writeServeRequest(t, inbox, serveOlderID)
		answerPath := writeServeAnswer(t, answers, serveOlderID)
		before, err := os.ReadFile(answerPath)
		if err != nil {
			t.Fatal(err)
		}
		steps := &serveFakeSteps{}
		var out bytes.Buffer
		env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: steps, now: serveClock, out: &out}

		if err := runTownDeployerServeIn(context.Background(), env); err != nil {
			t.Fatalf("runTownDeployerServeIn = %v", err)
		}
		if steps.calls != 0 {
			t.Errorf("the steps ran %d times for an already answered request, want 0", steps.calls)
		}
		if got := serveNames(t, inbox); !slices.Equal(got, []string{serveOlderID + ".json"}) {
			t.Errorf("the inbox holds %v, want the request where the operator wrote it", got)
		}
		if got := serveNames(t, filepath.Join(state, "done")); len(got) != 1 || got[0] != serveOlderID+".json" {
			t.Errorf("done holds %v, want the request's record", got)
		}
		after, err := os.ReadFile(answerPath)
		if err != nil || !bytes.Equal(before, after) {
			t.Errorf("the earlier answer changed: %v, %q to %q", err, before, after)
		}
		if !strings.Contains(out.String(), "was already answered") {
			t.Errorf("the command printed %q, want it to say the request was already answered", out.String())
		}
	})

	refusals := []struct {
		name    string
		once    bool
		steps   bool
		prepare func(t *testing.T, inbox, state string)
		wantErr string
	}{
		{name: "refuses without --once", once: false, steps: true, wantErr: "needs --once"},
		{name: "refuses with no steps wired", once: true, steps: false, wantErr: "no plan, apply or rollback steps wired"},
		{
			name: "refuses when <state>/done is missing", once: true, steps: true,
			prepare: func(t *testing.T, _, state string) {
				if err := os.Remove(filepath.Join(state, "done")); err != nil {
					t.Fatalf("removing done: %v", err)
				}
			},
			wantErr: "to record a handled request in",
		},
		{
			name: "refuses when <state>/done is a file", once: true, steps: true,
			prepare: func(t *testing.T, _, state string) {
				done := filepath.Join(state, "done")
				if err := os.Remove(done); err != nil {
					t.Fatalf("removing done: %v", err)
				}
				if err := os.WriteFile(done, nil, 0o644); err != nil {
					t.Fatalf("writing done as a file: %v", err)
				}
			},
			wantErr: "to be a directory",
		},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inbox, answers, state := newServeTestDirs(t)
			writeServeRequest(t, inbox, serveOlderID)
			if tc.prepare != nil {
				tc.prepare(t, inbox, state)
			}
			steps := &serveFakeSteps{}
			env := townDeployerServeEnv{once: tc.once, inbox: inbox, answers: answers, state: state, now: serveClock, out: &bytes.Buffer{}}
			if tc.steps {
				env.steps = steps
			}

			err := runTownDeployerServeIn(context.Background(), env)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("runTownDeployerServeIn = %v, want an error containing %q", err, tc.wantErr)
			}
			if steps.calls != 0 {
				t.Errorf("the steps planned %d times on a refused run, want 0", steps.calls)
			}
			if got := serveNames(t, answers); len(got) != 0 {
				t.Errorf("a refused run wrote answers %v, want none", got)
			}
		})
	}

	t.Run("skips a dotfile and a directory ahead of a valid request and leaves them alone", func(t *testing.T) {
		t.Parallel()
		inbox, answers, state := newServeTestDirs(t)
		if err := os.WriteFile(filepath.Join(inbox, ".DS_Store"), []byte("junk"), 0o644); err != nil {
			t.Fatal(err)
		}
		// A directory that sorts before the request and even carries a request's name.
		if err := os.Mkdir(filepath.Join(inbox, "00000000T000000Z-00000000.json"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeServeRequest(t, inbox, serveOlderID)
		steps := &serveFakeSteps{}
		env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: steps, now: serveClock, out: &bytes.Buffer{}}

		if err := runTownDeployerServeIn(context.Background(), env); err != nil {
			t.Fatalf("runTownDeployerServeIn = %v, want the valid request answered", err)
		}
		if steps.calls != 1 {
			t.Errorf("the steps planned %d times, want 1", steps.calls)
		}
		if got := serveNames(t, inbox); !slices.Equal(got, []string{".DS_Store", "00000000T000000Z-00000000.json", serveOlderID + ".json"}) {
			t.Errorf("the inbox holds %v, want the dotfile, the directory and the request untouched", got)
		}
		if got := serveNames(t, filepath.Join(state, "done")); !slices.Equal(got, []string{serveOlderID + ".json"}) {
			t.Errorf("done holds %v, want only the valid request", got)
		}
	})
	t.Run("an inbox of nothing that is a request says so and answers nothing", func(t *testing.T) {
		t.Parallel()
		inbox, answers, state := newServeTestDirs(t)
		if err := os.WriteFile(filepath.Join(inbox, ".DS_Store"), []byte("junk"), 0o644); err != nil {
			t.Fatal(err)
		}
		steps := &serveFakeSteps{}
		var out bytes.Buffer
		env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: steps, now: serveClock, out: &out}

		if err := runTownDeployerServeIn(context.Background(), env); err != nil {
			t.Fatalf("runTownDeployerServeIn = %v, want nil for an inbox with no request", err)
		}
		if out.String() != "deployer: no request in the inbox\n" {
			t.Errorf("output = %q, want the no-request line, so a caller tells nothing-to-answer from a silent success", out.String())
		}
		if steps.calls != 0 || len(serveNames(t, answers)) != 0 {
			t.Errorf("the steps planned %d times and answers %v, want nothing", steps.calls, serveNames(t, answers))
		}
	})
	t.Run("answers nothing from an empty inbox", func(t *testing.T) {
		t.Parallel()
		inbox, answers, state := newServeTestDirs(t)
		steps := &serveFakeSteps{}
		env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: steps, now: serveClock, out: &bytes.Buffer{}}

		if err := runTownDeployerServeIn(context.Background(), env); err != nil {
			t.Fatalf("runTownDeployerServeIn = %v, want nil for an empty inbox", err)
		}
		if steps.calls != 0 {
			t.Errorf("the steps planned %d times for an empty inbox, want 0", steps.calls)
		}
	})
}

// serveFailingWriter is an output that cannot be written.
type serveFailingWriter struct{}

func (serveFailingWriter) Write([]byte) (int, error) { return 0, errors.New("pipe closed") }

func serveFailingRecord(string, []byte) error { return errors.New("disk full") }

// TestTownDeployerServeOnceFails: each step of the run that can fail is an error naming its own
// cause: an inbox, request, answer or record that cannot be read or written (gt-fqsb68, gt-h4e9wd).
func TestTownDeployerServeOnceFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		prepare   func(t *testing.T, env *townDeployerServeEnv)
		wantErr   string
		wantCalls int
	}{
		{"an inbox that cannot be read", func(t *testing.T, env *townDeployerServeEnv) {
			env.inbox = filepath.Join(filepath.Dir(env.inbox), "no-such-inbox")
		}, "reading the inbox", 0},
		{"a request that cannot be read", func(t *testing.T, env *townDeployerServeEnv) {
			env.readFile = func(string) ([]byte, error) { return nil, errors.New("disk gone") }
		}, "reading the request", 0},
		{"an answer that cannot be written", func(t *testing.T, env *townDeployerServeEnv) {
			env.answers = filepath.Join(filepath.Dir(env.answers), "no-such-answers", "deeper")
		}, "writing the answer to the request", 1},
		{"a request whose record cannot be written", func(t *testing.T, env *townDeployerServeEnv) {
			env.writeRecord = serveFailingRecord
		}, "recording the request", 1},
		{"an already answered request whose record cannot be written", func(t *testing.T, env *townDeployerServeEnv) {
			writeServeAnswer(t, env.answers, serveOlderID)
			env.writeRecord = serveFailingRecord
		}, "recording the already answered request", 0},
		{"a record check that cannot answer", func(t *testing.T, env *townDeployerServeEnv) {
			env.recordStat = func(string) (fs.FileInfo, error) { return nil, errors.New("disk gone") }
		}, "checking whether the request", 0},
		{"an already answered request whose record cannot be printed", func(t *testing.T, env *townDeployerServeEnv) {
			writeServeAnswer(t, env.answers, serveOlderID)
			env.out = serveFailingWriter{}
		}, "was already answered and is recorded, but printing that failed", 0},
		{"an answer whose existence cannot be checked", func(t *testing.T, env *townDeployerServeEnv) {
			// A path under a regular file: Stat answers ENOTDIR, which is not "no answer yet".
			blocker := filepath.Join(filepath.Dir(env.answers), "answers-file")
			if err := os.WriteFile(blocker, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			env.answers = filepath.Join(blocker, "answers")
		}, "already has an answer", 0},
		{"a no-request line that cannot be printed", func(t *testing.T, env *townDeployerServeEnv) {
			if err := os.Remove(filepath.Join(env.inbox, serveOlderID+".json")); err != nil {
				t.Fatal(err)
			}
			env.out = serveFailingWriter{}
		}, "printing the no-request line", 0},
		{"a status line that cannot be printed", func(t *testing.T, env *townDeployerServeEnv) {
			env.out = serveFailingWriter{}
		}, "is answered, but printing its status failed", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inbox, answers, state := newServeTestDirs(t)
			writeServeRequest(t, inbox, serveOlderID)
			steps := &serveFakeSteps{}
			env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: steps, now: serveClock, out: &bytes.Buffer{}}
			tc.prepare(t, &env)

			err := runTownDeployerServeIn(context.Background(), env)

			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("runTownDeployerServeIn = %v, want an error containing %q", err, tc.wantErr)
			}
			if steps.calls != tc.wantCalls {
				t.Errorf("the steps ran %d times, want %d", steps.calls, tc.wantCalls)
			}
		})
	}
}

// TestTownDeployerServePrintsFailedReason: a failed step's error reaches the output, not the file (gt-8ghj5q).
func TestTownDeployerServePrintsFailedReason(t *testing.T) {
	t.Parallel()
	// Token-shaped, so the answer file is held to carrying none of it.
	cause := "kubectl: " + "AK" + "IA" + strings.Repeat("Q", 16)
	for _, tc := range []struct {
		kind   string
		steps  *serveFakeSteps
		detail string
	}{
		{deployerinbox.KindPlan, &serveFakeSteps{planErr: errors.New(cause)}, "the plan step failed"},
		{deployerinbox.KindApply, &serveFakeSteps{applyErr: errors.New(cause)}, "the apply failed"},
		{deployerinbox.KindRollback, &serveFakeSteps{rollbackErr: errors.New(cause)}, "the rollback failed"},
	} {
		tc := tc
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()
			inbox, answers, state := newServeTestDirs(t)
			data := `{"id":"` + serveOlderID + `","kind":"` + tc.kind + `","plan":"` + servePlan + `"}`
			if err := os.WriteFile(filepath.Join(inbox, serveOlderID+".json"), []byte(data), 0o644); err != nil {
				t.Fatalf("writing the request %s: %v", serveOlderID, err)
			}
			var out bytes.Buffer
			env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: tc.steps, now: serveClock, out: &out}

			if err := runTownDeployerServeIn(context.Background(), env); err != nil {
				t.Fatalf("runTownDeployerServeIn = %v, want the failed answer written and recorded", err)
			}

			answerPath := filepath.Join(answers, serveOlderID+".json")
			wantOut := "deployer: request " + serveOlderID + " failed: " + cause + "\nid: " + serveOlderID + "\nstatus: failed\nanswer: " + answerPath + "\n"
			if out.String() != wantOut {
				t.Errorf("the command printed %q, want %q", out.String(), wantOut)
			}
			got, err := os.ReadFile(answerPath)
			if err != nil {
				t.Fatalf("reading the answer: %v", err)
			}
			// The fixed fields alone, so a key added for the error would differ.
			want := `{"id":"` + serveOlderID + `","status":"failed","plan_sha256":"","detail":"` + tc.detail + `","at":"2026-11-19T18:15:00Z"}`
			if string(got) != want {
				t.Errorf("the answer file is %s, want %s: the step's error never enters the file", got, want)
			}
		})
	}
}

// TestTownDeployerServePrintsTheFailedReasonBeforeTheRecord: the reason line is
// written before the record, so a record write that fails still leaves the reason
// in the runner's log and returns an error (gt-h4e9wd).
func TestTownDeployerServePrintsTheFailedReasonBeforeTheRecord(t *testing.T) {
	t.Parallel()
	inbox, answers, state := newServeTestDirs(t)
	writeServeRequest(t, inbox, serveOlderID)
	var out bytes.Buffer
	// What the output holds at the moment the record is written: the reason must already be in it.
	var printedAtRecord string
	env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: &serveFakeSteps{planErr: errors.New("plan failed")}, now: serveClock, out: &out}
	env.writeRecord = func(string, []byte) error {
		printedAtRecord = out.String()
		return errors.New("disk full")
	}

	err := runTownDeployerServeIn(context.Background(), env)

	want := "deployer: request " + serveOlderID + " failed: plan failed\n"
	if err == nil || !strings.Contains(err.Error(), "recording the request") {
		t.Errorf("runTownDeployerServeIn = %v, want a record-write error naming the request", err)
	}
	if !strings.Contains(printedAtRecord, want) {
		t.Errorf("the record was written with output %q, want the reason %q printed before it", printedAtRecord, want)
	}
}

// TestTownDeployerServeSkipsRecordedNames: a name done holds, a link included, is skipped (gt-h4e9wd).
func TestTownDeployerServeSkipsRecordedNames(t *testing.T) {
	t.Parallel()
	t.Run("a regular record skips its request and the next one is answered", func(t *testing.T) {
		t.Parallel()
		inbox, answers, state := newServeTestDirs(t)
		writeServeRequest(t, inbox, serveOlderID)
		writeServeRequest(t, inbox, serveNewerID)
		if err := os.WriteFile(filepath.Join(state, "done", serveOlderID+".json"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		steps := &serveFakeSteps{}
		env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: steps, now: serveClock, out: &bytes.Buffer{}}

		if err := runTownDeployerServeIn(context.Background(), env); err != nil {
			t.Fatalf("runTownDeployerServeIn = %v", err)
		}
		if steps.calls != 1 {
			t.Errorf("the steps planned %d times, want 1 for the newer request alone", steps.calls)
		}
		if got := serveNames(t, answers); !slices.Equal(got, []string{serveNewerID + ".json"}) {
			t.Errorf("answers hold %v, want only the newer request's answer", got)
		}
	})
	t.Run("a dangling link in done is a record: it is skipped and never written through", func(t *testing.T) {
		t.Parallel()
		inbox, answers, state := newServeTestDirs(t)
		writeServeRequest(t, inbox, serveOlderID)
		gone := filepath.Join(state, "gone")
		if err := os.Symlink(gone, filepath.Join(state, "done", serveOlderID+".json")); err != nil {
			t.Fatal(err)
		}
		steps := &serveFakeSteps{}
		var out bytes.Buffer
		env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: steps, now: serveClock, out: &out}

		if err := runTownDeployerServeIn(context.Background(), env); err != nil {
			t.Fatalf("runTownDeployerServeIn = %v", err)
		}
		if steps.calls != 0 || out.String() != "deployer: no request in the inbox\n" {
			t.Errorf("the steps planned %d times and the output is %q, want no step and the no-request line", steps.calls, out.String())
		}
		if _, err := os.Lstat(gone); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the link's target was created: %v", err)
		}
	})
}

// TestTownDeployerServeRecordDoesNotFollowALink: a link that appears after the selection check is
// not written through, so the record write fails and the link's target is never created (gt-h4e9wd).
func TestTownDeployerServeRecordDoesNotFollowALink(t *testing.T) {
	t.Parallel()
	inbox, answers, state := newServeTestDirs(t)
	writeServeRequest(t, inbox, serveOlderID)
	gone := filepath.Join(state, "gone")
	if err := os.Symlink(gone, filepath.Join(state, "done", serveOlderID+".json")); err != nil {
		t.Fatal(err)
	}
	env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: &serveFakeSteps{}, now: serveClock, out: &bytes.Buffer{}}
	// The check answers not-exist, as it would before the link was made.
	env.recordStat = func(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist }

	err := runTownDeployerServeIn(context.Background(), env)

	if err == nil || !strings.Contains(err.Error(), "recording the request") {
		t.Errorf("runTownDeployerServeIn = %v, want a record-write error", err)
	}
	if _, statErr := os.Lstat(gone); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("the record write followed the link and created its target: %v", statErr)
	}
}

// TestTownDeployerServeRefusesAFailedStepReasonThatCannotBePrinted: the reason
// line's write failure is the run's error (gt-8ghj5q).
func TestTownDeployerServeRefusesAFailedStepReasonThatCannotBePrinted(t *testing.T) {
	t.Parallel()
	inbox, answers, state := newServeTestDirs(t)
	writeServeRequest(t, inbox, serveOlderID)
	env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: &serveFakeSteps{planErr: errors.New("plan failed")}, now: serveClock, out: serveFailingWriter{}}

	err := runTownDeployerServeIn(context.Background(), env)

	if err == nil || !strings.Contains(err.Error(), "printing the failed step's reason") {
		t.Errorf("runTownDeployerServeIn = %v, want an error naming the reason line", err)
	}
}

func serveClock() time.Time {
	return time.Date(2026, 11, 19, 18, 15, 0, 0, time.UTC)
}

// TestRealStepsReadPlanRefuses: ReadPlan returns an error for a plan it cannot name or read, so a rollback never undoes a plan it did not read (gt-7ucfl2).
func TestRealStepsReadPlanRefuses(t *testing.T) {
	t.Parallel()

	state := t.TempDir()
	cases := []struct {
		name  string
		state string
		plan  string
	}{
		{name: "no state directory", state: "", plan: "pe-1"},
		{name: "a plan name that is a path", state: state, plan: "../pe-1"},
		{name: "a plan with no record on disk", state: state, plan: "pe-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newRealSteps(tc.state, filepath.Join(state, "inbox"), "", "", "")

			if _, err := s.ReadPlan(context.Background(), tc.plan); err == nil {
				t.Errorf("ReadPlan(%q) = nil error, want the plan refused", tc.plan)
			}
		})
	}
}
