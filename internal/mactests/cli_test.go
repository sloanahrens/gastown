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
	for _, tc := range []struct{ out, want string }{
		{"gt version 1.2.1 (dev: main@0123456789ab)\n", "0123456789ab"},
		{"gt version 1.2.1 (dev: 0123456789ab)\n", "0123456789ab"},
		{"gt version 1.2.1 (dev: main@0123456789ab)\nTimestamp: x\nGo version: y\n", "0123456789ab"},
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
		args   string
		fake   fakeRunner
		out    string
		verErr error
		code   int
		record bool
	}{
		{"--repo u --dir $D --go /g", fakeRunner{}, "", nil, 2, false, false},
		{"--repo u --dir $D --go /g --gt /gt --sha 0123456", fakeRunner{}, "", nil, 2, false, false},
		{"--bogus", fakeRunner{}, "", nil, 2, false, false},
		{"--repo u --dir $D --go /g --sha 0123456 extra", fakeRunner{}, "", nil, 2, false, false},
		{"--repo u --dir $D --sha 0123456", fakeRunner{}, "", nil, 2, false, false},
		{"--repo u --dir $D --go /g --gt /gt", fakeRunner{}, "", errGitFailed, 1, false, false},
		{"--repo u --dir $D --go /g --gt /gt", fakeRunner{}, "gt version 1.2.1 (dev)\n", nil, 1, false, false},
		{"--repo u --dir $D --go /g --sha 0123456", fakeRunner{goEnv: "c\nm\ne\n"}, "", nil, 0, true, false},
		{"--repo u --dir $D --go /g --gt /gt", fakeRunner{goEnv: "c\nm\ne\n"}, "gt version 1.2.1 (dev: main@" + runSHA[:12] + ")\n", nil, 0, true, false},
		{"--repo u --dir $D --go /g --sha 0123456", fakeRunner{goEnv: "c\nm\ne\n", failTest: true}, "", nil, 1, true, false},
		{"--repo u --dir $D --go /g --sha 0123456", fakeRunner{gitFail: "fetch"}, "", nil, 1, true, false},
	} {
		dir := t.TempDir()
		writeRunRepo(t, dir, "module example.com/m\n", "run internal/a TestAlpha\n")
		run := func(ctx context.Context, d string, env []string, name string, args ...string) ([]byte, error) {
			if len(args) == 1 && args[0] == "version" {
				if d != "" || env != nil || name != "/gt" {
					t.Errorf("version call dir %q env %v name %q; want caller environment", d, env, name)
				}
				return []byte(tc.out), tc.verErr
			}
			return tc.fake.run(ctx, d, env, name, args...)
		}
		if got := Main(context.Background(), strings.Fields(strings.ReplaceAll(tc.args, "$D", dir)), io.Discard, run); got != tc.code {
			t.Fatalf("Main(%s) = %d, want %d", tc.args, got, tc.code)
		}
		if _, err := os.Stat(filepath.Join(dir, "latest.json")); (err == nil) != tc.record {
			t.Errorf("record present = %v, want %v (err %v)", err == nil, tc.record, err)
		}
	}
}
