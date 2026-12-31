package mactests

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVersionCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, out, want string }{
		{"branch and commit", "gt version 1.2.1 (dev: main@0123456789ab)\n", "0123456789ab"},
		{"commit only", "gt version 1.2.1 (dev: 0123456789ab)\n", "0123456789ab"},
		{"verbose", "gt version 1.2.1 (dev: main@0123456789ab)\nTimestamp: x\nGo version: y\n", "0123456789ab"},
		{"no commit", "gt version 1.2.1 (dev)\n", ""},
		{"unknown stamp", "gt version 1.2.1 (dev: unknown)\n", ""},
		{"short output", "1.2.1-dev\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := VersionCommit(tc.out)
			if tc.want == "" {
				if err == nil {
					t.Fatalf("VersionCommit(%q) = %q, want error", tc.out, got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("VersionCommit(%q) = %q, %v; want %q", tc.out, got, err, tc.want)
			}
		})
	}
}

func TestMainExitCodes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		args   string
		fake   fakeRunner
		out    string
		verErr error
		code   int
		record bool
		pre    bool
	}{
		{"neither --gt nor --sha", "--repo u --dir $D --go /g", fakeRunner{}, "", nil, 2, false, false},
		{"both --gt and --sha", "--repo u --dir $D --go /g --gt /gt --sha 0123456", fakeRunner{}, "", nil, 2, false, false},
		{"unknown flag", "--bogus", fakeRunner{}, "", nil, 2, false, false},
		{"extra argument", "--repo u --dir $D --go /g --sha 0123456 extra", fakeRunner{}, "", nil, 2, false, false},
		{"missing --go", "--repo u --dir $D --sha 0123456", fakeRunner{}, "", nil, 2, false, false},
		{"gt version fails", "--repo u --dir $D --go /g --gt /gt", fakeRunner{}, "", errGitFailed, 1, false, false},
		{"gt version names no commit", "--repo u --dir $D --go /g --gt /gt", fakeRunner{}, "gt version 1.2.1 (dev)\n", nil, 1, false, false},
		{"sha all pass", "--repo u --dir $D --go /g --sha 0123456", fakeRunner{goEnv: "c\nm\ne\n"}, "", nil, 0, true, false},
		{"gt commit all pass", "--repo u --dir $D --go /g --gt /gt", fakeRunner{goEnv: "c\nm\ne\n"}, "gt version 1.2.1 (dev: main@" + runSHA[:12] + ")\n", nil, 0, true, false},
		{"failing test", "--repo u --dir $D --go /g --sha 0123456", fakeRunner{goEnv: "c\nm\ne\n", failTest: true}, "", nil, 1, true, false},
		{"run error", "--repo u --dir $D --go /g --sha 0123456", fakeRunner{gitFail: "fetch"}, "", nil, 1, true, false},
		{"recorded commit runs nothing", "--repo u --dir $D --go /g --sha 0123456789", fakeRunner{}, "", nil, 0, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeRunRepo(t, dir, "module example.com/m\n", "run internal/a TestAlpha\n")
			if tc.pre {
				must(t, WriteRecord(filepath.Join(dir, "latest.json"), Record{Commit: runSHA, Results: []Result{{Package: "p", Test: "T", Result: "pass"}}}))
			}
			f := tc.fake
			run := func(ctx context.Context, d string, env []string, name string, args ...string) ([]byte, error) {
				if len(args) == 1 && args[0] == "version" {
					if d != "" || env != nil || name != "/gt" {
						t.Errorf("version call dir %q env %v name %q; want caller environment", d, env, name)
					}
					return []byte(tc.out), tc.verErr
				}
				return f.run(ctx, d, env, name, args...)
			}
			got := Main(context.Background(), strings.Fields(strings.ReplaceAll(tc.args, "$D", dir)), io.Discard, run)
			_, err := os.Stat(filepath.Join(dir, "latest.json"))
			if got != tc.code {
				t.Fatalf("Main(%s) = %d, want %d", tc.args, got, tc.code)
			}
			if (err == nil) != tc.record {
				t.Errorf("record present = %v, want %v (err %v)", err == nil, tc.record, err)
			}
		})
	}
}
