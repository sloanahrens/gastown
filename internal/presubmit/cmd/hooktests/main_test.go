package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/unittier"
)

func TestMain(m *testing.M) { os.Exit(unittier.Main(m)) }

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
			code := run(tt.args, out, func([]string) ([]byte, error) {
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
