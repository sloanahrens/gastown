package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/steveyegge/gastown/internal/testutil/unittier"
)

func TestMain(m *testing.M) { os.Exit(unittier.Main(m)) }

// hookRepoFS is a repository holding the integration test the .githooks/ rule requires (gt-osz2aa).
var hookRepoFS = fstest.MapFS{
	"internal/makegate/prepush_integration_test.go": {Data: []byte("//go:build integration\n\npackage makegate\n\nfunc TestIntegrationPrePush(t *testing.T) {}\n")},
}

// TestRun drives run for no hook change, a changed hook file, a failed diff, a failed test run and bad flags (gt-jezdsr).
func TestRun(t *testing.T) {
	t.Parallel()
	const changed, goArgs = "M\t.githooks/pre-push\n", "test -tags integration -count=1 -run ^TestIntegrationPrePush ./internal/makegate"
	for _, tt := range []struct {
		name, diff, want string
		gitErr, goErr    error
		args             []string
		code             int
	}{
		{"nothing changed", "", "nothing under .githooks/ changed", nil, nil, nil, 0},
		{"a changed hook file", changed, "streamed:" + goArgs, nil, nil, nil, 0},
		{"a failed diff", "", "git diff --name-status origin/main...HEAD: exit status 128", errors.New("exit status 128"), nil, nil, 1},
		{"a failed test run", changed, "exit status 1", nil, errors.New("exit status 1"), nil, 1},
		{"a bad flag", "", "flag provided", nil, nil, []string{"-nope"}, 2},
		{"an empty base", "", "-base names the ref", nil, nil, []string{"-base", ""}, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			out := new(bytes.Buffer)
			code := run(tt.args, out, hookRepoFS, func([]string) ([]byte, error) {
				return []byte(tt.diff), tt.gitErr
			}, func(a []string, w io.Writer) error {
				_, _ = io.WriteString(w, "streamed:"+strings.Join(a, " "))
				return tt.goErr
			})
			if code != tt.code || !strings.Contains(out.String(), tt.want) {
				t.Errorf("run = code %d, out %q; want code %d, out with %q", code, out.String(), tt.code, tt.want)
			}
		})
	}
}

// TestRunRefusesUnmatchedHookPattern drives run for a changed hook file whose rule matches a test, matches none, and no hook change at all (gt-osz2aa).
func TestRunRefusesUnmatchedHookPattern(t *testing.T) {
	t.Parallel()
	const changed = "M\t.githooks/pre-push\n"
	unmatched := fstest.MapFS{"internal/makegate/prepush_integration_test.go": {Data: []byte("//go:build integration\n\npackage makegate\n\nfunc TestRenamed(t *testing.T) {}\n")}}
	for _, tt := range []struct {
		name, diff, want string
		repo             fstest.MapFS
		code             int
		goRan            bool
	}{
		{"unmatched pattern", changed, "hook rule .githooks/", unmatched, 1, false},
		{"nothing to run", "", "nothing under .githooks/ changed", fstest.MapFS{}, 0, false},
		{"matched pattern", changed, "streamed:test -tags integration -count=1 -run ^TestIntegrationPrePush ./internal/makegate", hookRepoFS, 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			goRan := false
			code := run(nil, &out, tt.repo, func([]string) ([]byte, error) {
				return []byte(tt.diff), nil
			}, func(a []string, w io.Writer) error {
				goRan = true
				_, _ = io.WriteString(w, "streamed:"+strings.Join(a, " "))
				return nil
			})
			if code != tt.code || goRan != tt.goRan || !strings.Contains(out.String(), tt.want) {
				t.Errorf("run = code %d, goRan %v, out %q; want code %d, goRan %v, out with %q", code, goRan, out.String(), tt.code, tt.goRan, tt.want)
			}
		})
	}
}
