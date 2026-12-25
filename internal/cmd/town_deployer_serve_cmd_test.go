package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/steveyegge/gastown/internal/clusterapproval"
	"github.com/steveyegge/gastown/internal/deployerinbox"
)

// serveCtxKey marks the command's context, so a test can see it reach the plan step.
type serveCtxKey struct{}

// serveCtxSteps is serveFakeSteps that also records the context its plan step ran under.
type serveCtxSteps struct {
	serveFakeSteps
	ctx context.Context
}

func (f *serveCtxSteps) Plan(ctx context.Context, id string) (clusterapproval.Plan, error) {
	f.ctx = ctx
	return f.serveFakeSteps.Plan(ctx, id)
}

// TestTownDeployerServeCommand: serve is registered under gt town deployer, takes no
// arguments, marks four flags required, and hands the run their values and the command's
// context (gt-p1ej8c). It drives the wrapper with a fixed deployer user, so the user check
// that runs before the request is satisfied without reading the host's identity.
func TestTownDeployerServeCommand(t *testing.T) { //testpolicy:allow parallel — it drives the process-wide serve command and the serveSteps seam init registers once
	found := lookupCommand(townDeployerCmd, []string{"serve"})
	if found == nil {
		t.Fatal("gt town deployer has no serve command")
	}
	if found != townDeployerServeCmd || found.Use != "serve" {
		t.Fatalf("gt town deployer serve resolves to use %q; want the serve command", found.Use)
	}
	if err := found.Args(found, []string{"extra"}); err == nil {
		t.Error("serve accepted an argument, want a command that takes none")
	}
	for _, name := range []string{"as-user", "inbox", "answers", "state"} {
		f := found.Flags().Lookup(name)
		if f == nil || !slices.Equal(f.Annotations[cobra.BashCompOneRequiredFlag], []string{"true"}) {
			t.Errorf("--%s = %v, want a flag marked required", name, f)
		}
	}
	// The town is optional: a run that names none finds it from the working directory.
	if f := found.Flags().Lookup("town"); f == nil || f.Annotations[cobra.BashCompOneRequiredFlag] != nil {
		t.Errorf("--town = %v, want the optional town flag", f)
	}
	// The run is handed the flags' values: the request answers and --state/done takes it.
	inbox, answers, state := newServeTestDirs(t)
	writeServeRequest(t, inbox, serveOlderID)
	steps := &serveCtxSteps{}
	serveSteps = steps //testpolicy:allow no-global-swap — serveSteps is the production steps seam gt-1afrbd fills, and the run reads the steps only from it
	var out bytes.Buffer
	found.SetOut(&out)
	prevCtx := found.Context()
	ctx := context.WithValue(context.Background(), serveCtxKey{}, "serve-run")
	found.SetContext(ctx)
	t.Cleanup(func() {
		serveSteps = nil //testpolicy:allow no-global-swap — restores the seam set above
		found.SetOut(nil)
		found.SetContext(prevCtx)
		found.Flags().VisitAll(func(f *pflag.Flag) { _ = f.Value.Set(f.DefValue) })
	})
	if err := found.Flags().Parse([]string{"--once", "--as-user", "deployer", "--inbox", inbox, "--answers", answers, "--state", state}); err != nil {
		t.Fatalf("parsing the flags: %v", err)
	}
	host := townDeployerServeHost{getenv: func(string) string { return "" }, current: deployerUser("deployer", "1000")}
	if err := runTownDeployerServeWithHost(found, host); err != nil {
		t.Fatalf("gt town deployer serve = %v", err)
	}
	if steps.calls != 1 {
		t.Errorf("the steps planned %d times, want 1: --once reached the run", steps.calls)
	}
	if steps.ctx == nil || steps.ctx.Value(serveCtxKey{}) != "serve-run" {
		t.Errorf("the plan step ran under %v, want the command's context: the run was not handed it", steps.ctx)
	}
	if got := serveNames(t, filepath.Join(state, "done")); !slices.Equal(got, []string{serveOlderID + ".json"}) {
		t.Errorf("done holds %v, want the request: --state reached the run", got)
	}
	if !strings.Contains(out.String(), "id: "+serveOlderID) {
		t.Errorf("output = %q, want the answered id on the command's output", out.String())
	}
}

// TestTownDeployerServeCommandFlagErrors: a flag read that fails is an error naming that flag.
func TestTownDeployerServeCommandFlagErrors(t *testing.T) {
	t.Parallel()
	names := []string{"once", "as-user", "inbox", "answers", "state", "town", "cluster", "sbx-inputs"}
	for i, missing := range names {
		t.Run("reading --"+missing, func(t *testing.T) {
			t.Parallel()
			cmd := &cobra.Command{}
			for _, name := range names[:i] {
				if name == "once" {
					cmd.Flags().Bool(name, false, "")
				} else {
					cmd.Flags().String(name, "", "")
				}
			}
			err := runTownDeployerServe(cmd, nil)
			if want := "reading --" + missing; err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("runTownDeployerServe = %v, want a refusal naming %q", err, want)
			}
		})
	}
}

// TestTownDeployerServeRefusesUser: serve refuses inside a pod and when the
// running user is not --as-user, by the rule the deployer credential commands
// follow (gt-5wyd9y), before it reads the inbox (gt-n0zcwa). The inbox named
// here does not exist, so a run that reached it would fail naming the inbox.
func TestTownDeployerServeRefusesUser(t *testing.T) { //testpolicy:allow parallel — the last subtest drives the process-wide serveSteps seam
	tests := []struct {
		name    string
		asUser  string
		getenv  func(string) string
		current func() (*user.User, error)
		wantErr string
	}{
		{name: "inside a pod", asUser: "deployer", getenv: func(string) string { return "10.20.30.40" }, current: deployerUser("deployer", "1000"), wantErr: "refuses inside a pod, where " + podEnv + " is set"},
		{name: "another running user", asUser: "deployer", getenv: func(string) string { return "" }, current: deployerUser("alice", "1001"), wantErr: `runs as "alice", not --as-user "deployer"`},
		{name: "no --as-user", asUser: "", getenv: func(string) string { return "" }, current: deployerUser("deployer", "1000"), wantErr: "needs --as-user"},
		{name: "the running user cannot be read", asUser: "deployer", getenv: func(string) string { return "" }, current: func() (*user.User, error) { return nil, errors.New("no user") }, wantErr: "reading the user"},
	}
	for _, tc := range tests {
		t.Run("refuses "+tc.name+" and reads no inbox", func(t *testing.T) {
			// The inbox does not exist, so a check that ran after the inbox was
			// read would report the inbox instead of the user.
			root := t.TempDir()
			inbox := filepath.Join(root, "no-such-inbox")
			answers := filepath.Join(root, "answers")
			state := filepath.Join(root, "state")
			cmd := serveCmdWithValues(t, "--once", "--as-user", tc.asUser, "--inbox", inbox, "--answers", answers, "--state", state)
			host := townDeployerServeHost{getenv: tc.getenv, current: tc.current}

			err := runTownDeployerServeWithHost(cmd, host)

			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("gt town deployer serve = %v, want a refusal containing %q", err, tc.wantErr)
			}
		})
	}

	t.Run("runs as --as-user", func(t *testing.T) {
		inbox, answers, state := newServeTestDirs(t)
		writeServeRequest(t, inbox, serveOlderID)
		steps := &serveFakeSteps{}
		serveSteps = steps                     //testpolicy:allow no-global-swap — serveSteps is the production steps seam gt-1afrbd fills, and the run reads the steps only from it
		t.Cleanup(func() { serveSteps = nil }) //testpolicy:allow no-global-swap — restores the seam set above
		cmd := serveCmdWithValues(t, "--once", "--as-user", "deployer", "--inbox", inbox, "--answers", answers, "--state", state)
		cmd.SetOut(new(bytes.Buffer))
		host := townDeployerServeHost{getenv: func(string) string { return "" }, current: deployerUser("deployer", "1000")}

		if err := runTownDeployerServeWithHost(cmd, host); err != nil {
			t.Fatalf("gt town deployer serve = %v", err)
		}
		if steps.calls != 1 {
			t.Errorf("the steps planned %d times, want 1: the right user is not refused", steps.calls)
		}
	})
}

// TestTownDeployerServeRefusesRelativeTown: a --town that is not an absolute path is
// refused before the inbox is read, so the request stays in it and no step runs (gt-8pae9o).
func TestTownDeployerServeRefusesRelativeTown(t *testing.T) { //testpolicy:allow parallel — it drives the process-wide serveSteps seam
	// A fake steps seam keeps a run that forgot the refusal from planning for real.
	serveSteps = &serveFakeSteps{}         //testpolicy:allow no-global-swap — the production steps seam, set for this run only
	t.Cleanup(func() { serveSteps = nil }) //testpolicy:allow no-global-swap — restores the seam set above
	inbox, answers, state := newServeTestDirs(t)
	writeServeRequest(t, inbox, serveOlderID)
	cmd := serveCmdWithValues(t, "--once", "--as-user", "deployer", "--inbox", inbox, "--answers", answers, "--state", state, "--town", "town")
	cmd.SetOut(new(bytes.Buffer))
	host := townDeployerServeHost{getenv: func(string) string { return "" }, current: deployerUser("deployer", "1000")}

	err := runTownDeployerServeWithHost(cmd, host)

	if err == nil || !strings.Contains(err.Error(), "--town") || !strings.Contains(err.Error(), "absolute path") {
		t.Fatalf("gt town deployer serve with --town town = %v, want a refusal naming --town and an absolute path", err)
	}
	if got := serveNames(t, inbox); !slices.Equal(got, []string{serveOlderID + ".json"}) {
		t.Errorf("the inbox holds %v, want the request left in place", got)
	}
	if got := serveNames(t, filepath.Join(state, "done")); len(got) != 0 {
		t.Errorf("done holds %v, want nothing moved", got)
	}
	if got := serveNames(t, answers); len(got) != 0 {
		t.Errorf("answers holds %v, want no answer written", got)
	}
}

// TestTownDeployerServeRefusesCluster: an unknown --cluster, gt-sbx with no or
// a relative --sbx-inputs, and a --sbx-inputs without gt-sbx are each refused
// before the inbox is read, so no request is taken (gt-fu89x8).
func TestTownDeployerServeRefusesCluster(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		cluster string
		sbx     string
		wantErr string
	}{
		{"an unknown cluster", "gt-prod", "", `--cluster "gt-prod" is not a cluster`},
		{"gt-sbx with no --sbx-inputs", clusterSbx, "", "needs --sbx-inputs"},
		{"gt-sbx with a relative --sbx-inputs", clusterSbx, "sbx-inputs", "--sbx-inputs \"sbx-inputs\" must be an absolute path"},
		{"--sbx-inputs without gt-sbx", clusterControl, "/srv/sbx", "--sbx-inputs is for --cluster gt-sbx only"},
	}
	for _, tc := range tests {
		t.Run("refuses "+tc.name+" and reads no inbox", func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			inbox := filepath.Join(root, "no-such-inbox")
			cmd := serveCmdWithValues(t, "--once", "--as-user", "deployer", "--inbox", inbox, "--answers", filepath.Join(root, "answers"), "--state", filepath.Join(root, "state"), "--cluster", tc.cluster, "--sbx-inputs", tc.sbx)
			host := townDeployerServeHost{getenv: func(string) string { return "" }, current: deployerUser("deployer", "1000")}
			err := runTownDeployerServeWithHost(cmd, host)

			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("gt town deployer serve with --cluster %q --sbx-inputs %q = %v, want a refusal containing %q", tc.cluster, tc.sbx, err, tc.wantErr)
			}
		})
	}
}

// serveCmdWithValues builds a command carrying serve's flags, parsed from args.
func serveCmdWithValues(t *testing.T, args ...string) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{}
	cmd.Flags().Bool("once", false, "")
	for _, name := range []string{"as-user", "inbox", "answers", "state", "town", "cluster", "sbx-inputs"} {
		cmd.Flags().String(name, "", "")
	}
	if err := cmd.Flags().Parse(args); err != nil {
		t.Fatalf("parsing the flags: %v", err)
	}
	return cmd
}

// serveReadAnswer decodes the answer published for id.
func serveReadAnswer(t *testing.T, answers, id string) deployerinbox.Answer {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(answers, id+".json"))
	if err != nil {
		t.Fatalf("reading the answer for %s: %v", id, err)
	}
	var answer deployerinbox.Answer
	if err := json.Unmarshal(data, &answer); err != nil {
		t.Fatalf("the answer for %s does not parse: %v\n%s", id, err, data)
	}
	return answer
}

// TestTownDeployerServeRefusesInvalid: an invalid oldest request is answered refused and recorded in
// <state>/rejected with no step run and its inbox file left in place; an unreadable inbox is an error.
func TestTownDeployerServeRefusesInvalid(t *testing.T) {
	t.Parallel()

	invalid := []struct {
		name    string
		content string
	}{
		{"not JSON", "not json"},
		{"an unknown key", `{"id":"` + serveOlderID + `","kind":"plan","plan":"` + servePlan + `","extra":"x"}`},
		{"a kind it does not handle", `{"id":"` + serveOlderID + `","kind":"destroy","plan":"` + servePlan + `"}`},
	}
	for _, tc := range invalid {
		t.Run("records "+tc.name+" in rejected with a refused answer, leaves it in the inbox and runs no step", func(t *testing.T) {
			t.Parallel()
			inbox, answers, state := newServeTestDirs(t)
			rejected := filepath.Join(state, "rejected")
			if err := os.MkdirAll(rejected, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(inbox, serveOlderID+".json"), []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			steps := &serveFakeSteps{}
			env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: steps, now: serveClock, out: &bytes.Buffer{}}

			err := runTownDeployerServeIn(context.Background(), env)

			if err == nil || !strings.Contains(err.Error(), "is not valid, so it is refused") {
				t.Fatalf("runTownDeployerServeIn = %v, want a refusal of the invalid request", err)
			}
			if steps.calls != 0 {
				t.Errorf("the steps planned %d times for an invalid request, want 0", steps.calls)
			}
			if got := serveNames(t, inbox); !slices.Equal(got, []string{serveOlderID + ".json"}) {
				t.Errorf("the inbox holds %v, want the invalid request left where the operator wrote it", got)
			}
			if got := serveNames(t, rejected); !slices.Equal(got, []string{serveOlderID + ".json"}) {
				t.Errorf("rejected holds %v, want the invalid request recorded", got)
			}
			if record, err := os.ReadFile(filepath.Join(rejected, serveOlderID+".json")); err != nil || string(record) != tc.content {
				t.Errorf("the record is %q (read: %v), want the request's own bytes %q", record, err, tc.content)
			}
			if got := serveNames(t, answers); !slices.Equal(got, []string{serveOlderID + ".json"}) {
				t.Errorf("answers holds %v, want exactly the refusal", got)
			}
			answer := serveReadAnswer(t, answers, serveOlderID)
			if answer.ID != serveOlderID || answer.Status != deployerinbox.StatusRefused || answer.PlanSHA256 != "" {
				t.Errorf("the answer is %q %q with plan %q, want %q refused with no plan", answer.ID, answer.Status, answer.PlanSHA256, serveOlderID)
			}
			if answer.Detail != detailInvalidRequest {
				t.Errorf("the answer detail is %q, want the fixed %q", answer.Detail, detailInvalidRequest)
			}
			if !answer.At.Equal(serveClock()) {
				t.Errorf("the answer is stamped %s, want the injected clock's %s", answer.At, serveClock())
			}

			if err := runTownDeployerServeIn(context.Background(), env); err != nil || steps.calls != 0 {
				t.Errorf("the next run = %v after %d steps, want the recorded request skipped", err, steps.calls)
			}
		})
	}

	t.Run("an invalid request whose answer is already published is recorded in rejected, left in the inbox and not answered again", func(t *testing.T) {
		t.Parallel()
		inbox, answers, state := newServeTestDirs(t)
		rejected := filepath.Join(state, "rejected")
		if err := os.MkdirAll(rejected, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(inbox, serveOlderID+".json"), []byte("not json"), 0o644); err != nil {
			t.Fatal(err)
		}
		answerPath := writeServeAnswer(t, answers, serveOlderID)
		before, err := os.ReadFile(answerPath)
		if err != nil {
			t.Fatal(err)
		}
		steps := &serveFakeSteps{}
		env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: steps, now: serveClock, out: &bytes.Buffer{}}

		if err := runTownDeployerServeIn(context.Background(), env); err == nil || !strings.Contains(err.Error(), "is not valid") {
			t.Fatalf("runTownDeployerServeIn = %v, want a refusal of the invalid request", err)
		}
		if got := serveNames(t, rejected); !slices.Equal(got, []string{serveOlderID + ".json"}) {
			t.Errorf("rejected holds %v, want the invalid request", got)
		}
		if got := serveNames(t, inbox); !slices.Equal(got, []string{serveOlderID + ".json"}) {
			t.Errorf("the inbox holds %v, want the request left where the operator wrote it", got)
		}
		after, err := os.ReadFile(answerPath)
		if err != nil || !bytes.Equal(before, after) {
			t.Errorf("the earlier answer changed: %v, %q to %q", err, before, after)
		}
	})

	// Each row is a refusal that happens before the request leaves the inbox or a step runs.
	refusals := []struct {
		name    string
		prepare func(t *testing.T, env *townDeployerServeEnv)
		wantErr string
	}{
		{"rejected is missing", func(t *testing.T, env *townDeployerServeEnv) {
			if err := os.Remove(filepath.Join(env.state, "rejected")); err != nil {
				t.Fatal(err)
			}
		}, "to record an invalid request in"},
		{"rejected is a file", func(t *testing.T, env *townDeployerServeEnv) {
			rejected := filepath.Join(env.state, "rejected")
			if err := os.Remove(rejected); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(rejected, nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}, "is recorded in"},
		{"the answer cannot be written", func(t *testing.T, env *townDeployerServeEnv) {
			env.answers = filepath.Join(filepath.Dir(env.answers), "no-such-answers")
		}, "writing the refusal of the invalid request"},
		{"the answer's existence cannot be checked", func(t *testing.T, env *townDeployerServeEnv) {
			// A path under a regular file: Stat answers ENOTDIR, which is not "no answer yet".
			blocker := filepath.Join(filepath.Dir(env.answers), "answers-file")
			if err := os.WriteFile(blocker, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			env.answers = filepath.Join(blocker, "answers")
		}, "already has an answer"},
		{"the record cannot be written", func(t *testing.T, env *townDeployerServeEnv) { env.writeRecord = serveFailingRecord }, "disk full"},
	}
	for _, tc := range refusals {
		t.Run("refuses when "+tc.name+" and leaves the request in the inbox", func(t *testing.T) {
			t.Parallel()
			inbox, answers, state := newServeTestDirs(t)
			if err := os.MkdirAll(filepath.Join(state, "rejected"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(inbox, serveOlderID+".json"), []byte("not json"), 0o644); err != nil {
				t.Fatal(err)
			}
			steps := &serveFakeSteps{}
			env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: steps, now: serveClock, out: &bytes.Buffer{}}
			tc.prepare(t, &env)

			err := runTownDeployerServeIn(context.Background(), env)

			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("runTownDeployerServeIn = %v, want an error containing %q", err, tc.wantErr)
			}
			if steps.calls != 0 {
				t.Errorf("the steps planned %d times on a refused run, want 0", steps.calls)
			}
			if got := serveNames(t, inbox); !slices.Equal(got, []string{serveOlderID + ".json"}) {
				t.Errorf("the inbox holds %v, want the invalid request left in place", got)
			}
		})
	}

	t.Run("a rejected check that cannot answer is an error and reads no request", func(t *testing.T) {
		t.Parallel()
		inbox, answers, state := newServeTestDirs(t)
		writeServeRequest(t, inbox, serveOlderID)
		steps := &serveFakeSteps{}
		env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: steps, now: serveClock, out: &bytes.Buffer{}}
		env.recordStat = func(path string) (fs.FileInfo, error) {
			if filepath.Dir(path) == filepath.Join(state, "rejected") {
				return nil, errors.New("disk gone")
			}
			return os.Lstat(path)
		}
		if err := runTownDeployerServeIn(context.Background(), env); err == nil || !strings.Contains(err.Error(), "is recorded in") || steps.calls != 0 {
			t.Errorf("runTownDeployerServeIn = %v after %d steps, want the failed check returned and no step", err, steps.calls)
		}
	})

	t.Run("an inbox that cannot be read is an error, not an empty run", func(t *testing.T) {
		t.Parallel()
		_, answers, state := newServeTestDirs(t)
		if err := os.MkdirAll(filepath.Join(state, "rejected"), 0o755); err != nil {
			t.Fatal(err)
		}
		steps := &serveFakeSteps{}
		var out bytes.Buffer
		env := townDeployerServeEnv{once: true, inbox: filepath.Join(state, "no-such-inbox"), answers: answers, state: state, steps: steps, now: serveClock, out: &out}

		err := runTownDeployerServeIn(context.Background(), env)

		if err == nil || !strings.Contains(err.Error(), "reading the inbox") {
			t.Fatalf("runTownDeployerServeIn = %v, want an error naming the unreadable inbox", err)
		}
		if out.Len() != 0 {
			t.Errorf("the command printed %q, want nothing: an unreadable inbox is not a run with no request", out.String())
		}
		if steps.calls != 0 || len(serveNames(t, answers)) != 0 {
			t.Errorf("the steps planned %d times and answers %v, want nothing", steps.calls, serveNames(t, answers))
		}
	})
}
