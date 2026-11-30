package cmd

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/update"
)

// pruneLiveTestDigest is a valid sha256 digest of one hex digit repeated 64
// times.
func pruneLiveTestDigest(c string) string { return "sha256:" + strings.Repeat(c, 64) }

// pruneLiveTestImage is a gastown image, in a registry, at digest c.
func pruneLiveTestImage(repo, c string) string {
	return "forgejo.test/bot/" + repo + "@" + pruneLiveTestDigest(c)
}

// pruneLiveTestListing is a kubectl List holding a Deployment and a CronJob
// that name gastown digests and a Pod that names another repository.
var pruneLiveTestListing = `{"kind":"List","items":[` +
	`{"kind":"Deployment","metadata":{"name":"daemon"},"spec":{"template":{"spec":{"containers":[{"image":"` + pruneLiveTestImage("gastown-daemon", "a") + `"}]}}}},` +
	`{"kind":"CronJob","metadata":{"name":"update"},"spec":{"jobTemplate":{"spec":{"template":{"spec":{"containers":[{"image":"` + pruneLiveTestImage("gastown-polecat", "b") + `"}]}}}}}},` +
	`{"kind":"Pod","metadata":{"name":"web"},"spec":{"containers":[{"image":"` + pruneLiveTestImage("nginx", "c") + `"}]}}` +
	`]}`

// TestUpdateImagesPruneLiveReader: the reader runs kubectl with exactly the
// gt-namespace argv the prune needs, carrying none of kubectl's config flags
// (they break the in-cluster config), under a context with a deadline, with no
// environment, and returns the digests the parser reads from its output.
func TestUpdateImagesPruneLiveReader(t *testing.T) {
	t.Parallel()
	var calls [][]string
	var readCtx context.Context
	run := func(ctx context.Context, extraEnv []string, name string, args ...string) ([]byte, error) {
		readCtx = ctx
		if len(extraEnv) != 0 {
			t.Errorf("the read was given %d environment entries, want none", len(extraEnv))
		}
		calls = append(calls, append([]string{name}, args...))
		return []byte(pruneLiveTestListing), nil
	}

	got, err := pruneLiveReader(run)(context.Background())
	if err != nil {
		t.Fatalf("pruneLiveReader: %v", err)
	}
	wantArgs := []string{"kubectl", "-n", "gt", "get", "deployment,cronjob,job,pod", "-o", "json"}
	if len(calls) != 1 {
		t.Fatalf("kubectl calls = %d, want one", len(calls))
	}
	if !slices.Equal(calls[0], wantArgs) {
		t.Errorf("kubectl argv = %v, want %v", calls[0], wantArgs)
	}
	for _, banned := range []string{"--request-timeout", "--context", "--kubeconfig"} {
		if slices.ContainsFunc(calls[0], func(arg string) bool {
			return arg == banned || strings.HasPrefix(arg, banned+"=")
		}) {
			t.Errorf("kubectl argv carries %s, which breaks kubectl's in-cluster config: %v", banned, calls[0])
		}
	}
	if _, ok := readCtx.Deadline(); !ok {
		t.Error("the read was given a context with no deadline")
	}
	want := map[string]string{
		pruneLiveTestDigest("a"): "Deployment/daemon",
		pruneLiveTestDigest("b"): "CronJob/update",
	}
	if !maps.Equal(got, want) {
		t.Errorf("digests = %v, want %v", got, want)
	}
}

// TestUpdateImagesPruneLiveReaderRefusals: a kubectl failure and output the
// parser refuses each return a nil map and an error saying the workloads could
// not be read, without echoing the command's output.
func TestUpdateImagesPruneLiveReaderRefusals(t *testing.T) {
	t.Parallel()
	runnerErr := errors.New("kubectl exited 1")
	cases := []struct {
		name   string
		out    []byte
		runErr error
		want   error
	}{
		{"the runner fails", nil, runnerErr, runnerErr},
		{"the output does not parse", []byte(`{"kind":"List","items":[`), nil, update.ErrPruneRefused},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := func(context.Context, []string, string, ...string) ([]byte, error) {
				return tc.out, tc.runErr
			}
			got, err := pruneLiveReader(run)(context.Background())
			if got != nil {
				t.Errorf("digests = %v with a failed read, want nil", got)
			}
			if err == nil {
				t.Fatal("the read succeeded over an input it could not read")
			}
			if !strings.Contains(err.Error(), "could not be read") {
				t.Errorf("error = %v, want it to say the live workloads could not be read", err)
			}
			if !errors.Is(err, tc.want) {
				t.Errorf("error = %v, want it to wrap %v", err, tc.want)
			}
			if len(tc.out) != 0 && strings.Contains(err.Error(), string(tc.out)) {
				t.Errorf("error echoes the command's output: %v", err)
			}
		})
	}
}
