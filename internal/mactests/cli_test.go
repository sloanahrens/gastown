package mactests

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestVersionCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ out, want string }{
		{"gt version 1.2.1 (dev: main@0123456789ab)\n", "0123456789ab"},
		{"gt version 1.2.1 (dev: 0123456789ab)\n", "0123456789ab"},
		{"gt version 1.2.1 (dev: main@0123456789ab)\nTimestamp: x\nGo version: y\n", "0123456789ab"},
		{"gt version 1.2.1 (dev: abcd)\n", "abcd"},
		{"gt version 1.2.1 (dev: " + strings.Repeat("a", 64) + ")\n", strings.Repeat("a", 64)},
		{"gt version 1.2.1 (dev: abc)\n", ""},
		{"gt version 1.2.1 (dev: " + strings.Repeat("a", 65) + ")\n", ""},
		{"gt version 1.2.1 (dev)\n", ""},
		{"gt version 1.2.1 (dev: unknown)\n", ""},
		{"1.2.1-dev\n", ""},
	} {
		got, err := VersionCommit(tc.out)
		if (tc.want == "" && err == nil) || (tc.want != "" && (err != nil || got != tc.want)) {
			t.Errorf("VersionCommit(%q) = %q, %v; want %q", tc.out, got, err, tc.want)
		}
	}
}

func TestMainExitCodes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args       string
		fake       fakeRunner
		out        string
		verErr     error
		code       int
		wantRecord string // "", "pass", "fail" or "error"
	}{
		{"--repo u --dir $D --go /g", fakeRunner{}, "", nil, 2, ""},
		{"--repo u --dir $D --go /g --gt /gt --sha 0123456", fakeRunner{}, "", nil, 2, ""},
		{"--bogus", fakeRunner{}, "", nil, 2, ""},
		{"--repo u --dir $D --go /g --sha 0123456 extra", fakeRunner{}, "", nil, 2, ""},
		{"--repo u --dir $D --sha 0123456", fakeRunner{}, "", nil, 2, ""},
		{"--repo u --dir $D --go /g --sha -x", fakeRunner{}, "", nil, 2, ""},
		{"--repo u --dir $D --go /g --gt /gt", fakeRunner{}, "", errGitFailed, 1, ""},
		{"--repo u --dir $D --go /g --gt /gt", fakeRunner{}, "gt version 1.2.1 (dev)\n", nil, 1, ""},
		{"--repo u --dir $D --go /g --sha 0123456", fakeRunner{goEnv: "c\nm\ne\n"}, "", nil, 0, "pass"},
		{"--repo u --dir $D --go /g --gt /gt", fakeRunner{goEnv: "c\nm\ne\n"}, "gt version 1.2.1 (dev: main@" + runSHA[:12] + ")\n", nil, 0, "pass"},
		{"--repo u --dir $D --go /g --sha 0123456", fakeRunner{goEnv: "c\nm\ne\n", failTest: true}, "", nil, 1, "fail"},
		{"--repo u --dir $D --go /g --sha 0123456", fakeRunner{gitFail: "fetch"}, "", nil, 1, "error"},
	} {
		dir := t.TempDir()
		writeRunRepo(t, dir, "module example.com/m\n", "run internal/a TestAlpha\n")
		run := func(ctx context.Context, d string, vars []string, name string, args ...string) ([]byte, error) {
			if len(args) == 1 && args[0] == "version" {
				if d != "" || vars != nil || name != "/gt" {
					t.Errorf("version call dir %q vars %v name %q; want caller environment", d, vars, name)
				}
				return []byte(tc.out), tc.verErr
			}
			return tc.fake.run(ctx, d, vars, name, args...)
		}
		if got := Main(context.Background(), strings.Fields(strings.ReplaceAll(tc.args, "$D", dir)), io.Discard, run); got != tc.code {
			t.Fatalf("Main(%s) = %d, want %d", tc.args, got, tc.code)
		}
		raw, err := os.ReadFile(filepath.Join(dir, "latest.json"))
		var rec Record
		have := err == nil && json.Unmarshal(raw, &rec) == nil
		var ok bool
		switch tc.wantRecord {
		case "":
			ok = !have && errors.Is(err, os.ErrNotExist)
		case "pass":
			ok = have && rec.Error == "" && len(rec.Results) > 0 && allPass(rec.Results)
		case "fail":
			ok = have && rec.Error == "" && slices.ContainsFunc(rec.Results, func(r Result) bool { return r.Result == "fail" })
		case "error":
			ok = have && rec.Error != "" && len(rec.Results) == 0
		}
		if !ok {
			t.Errorf("record = %s (err %v); want %q outcome", raw, err, tc.wantRecord)
		}
	}
}

func TestMainRecordedCommitExitsZero(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	at := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	must(t, WriteRecord(filepath.Join(dir, "latest.json"), Record{Commit: runSHA, Started: at, Finished: at, Results: []Result{{Package: "p", Test: "T", Result: "pass"}}}))
	f := &fakeRunner{}
	args := []string{"--repo", "u", "--dir", dir, "--go", "/g", "--sha", runSHA[:12]}
	if got := Main(context.Background(), args, io.Discard, f.run); got != 0 || f.gitCalls+f.envCalls+len(f.goTests) != 0 {
		t.Errorf("Main = %d with %d git, %d go env, %d go test calls; want 0 and none", got, f.gitCalls, f.envCalls, len(f.goTests))
	}
}
