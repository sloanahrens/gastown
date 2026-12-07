package polecatimage

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

// TestSeedLibsMainFlagsReachSeedLibraries pins the "two modules" row: --proxy and each --module reach SeedLibraries.
func TestSeedLibsMainFlagsReachSeedLibraries(t *testing.T) {
	t.Parallel()
	var got []string
	run := func(c SeedCmd) (string, error) {
		got = append(got, strings.Join(c.Argv, " ")+" | "+strings.Join(c.Env, " "))
		if c.Argv[1] == "list" {
			return c.Argv[len(c.Argv)-1] + " v1.0.0\n", nil
		}
		return "", nil
	}
	args := []string{"--root", "/cache", "--proxy", "http://proxy.example", "--module", "example.com/foo", "--module", "example.com/bar"}
	code := seedLibsMain(args, io.Discard, io.Discard, run)
	out := strings.Join(got, "\n")
	if code != 0 || !strings.Contains(out, "go list -m -versions example.com/bar") || !strings.Contains(out, "GOPROXY=http://proxy.example") {
		t.Errorf("seedLibsMain() = %d after:\n%s\nwant 0 with both modules and the proxy", code, out)
	}
}

// TestSeedLibsMainExitsThreeWithTheReason pins the refusal rows: a bad flag and a failed seed exit 3 with the reason.
func TestSeedLibsMainExitsThreeWithTheReason(t *testing.T) {
	t.Parallel()
	failing := func(SeedCmd) (string, error) { return "", errors.New("proxy is down") }
	tests := []struct {
		name string
		args []string
		run  SeedRunner
		want string
	}{
		{"a bad flag", []string{"--bogus"}, nil, "flag provided but not defined: -bogus"},
		{"a failed seed", []string{"--root", "/cache", "--proxy", "p", "--module", "example.com/foo"}, failing, "seed-libs: listing the published versions of example.com/foo: proxy is down"},
	}
	for _, tt := range tests {
		var stderr bytes.Buffer
		if code := seedLibsMain(tt.args, io.Discard, &stderr, tt.run); code != 3 || !strings.Contains(stderr.String(), tt.want) {
			t.Errorf("%s: seedLibsMain() = %d, stderr %q; want 3 holding %q", tt.name, code, stderr.String(), tt.want)
		}
	}
}

// TestSeedLibsMainIsAHelperRow finds seed-libs in the program's helper table, the dispatch runProgram routes through.
func TestSeedLibsMainIsAHelperRow(t *testing.T) {
	t.Parallel()
	if _, known := helperRunFor("seed-libs"); !known {
		t.Fatal("the helper table does not hold seed-libs")
	}
}
