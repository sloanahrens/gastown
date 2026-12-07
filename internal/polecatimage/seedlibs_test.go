package polecatimage

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/polecat/cachevol"
)

func TestSeedLibrariesDownloadsEveryVersion(t *testing.T) {
	t.Parallel()
	const root, proxy, workDir = "/cache", "http://proxy.example", "/work"
	var calls []SeedCmd
	run := func(c SeedCmd) (string, error) {
		calls = append(calls, c)
		return map[string]string{
			"example.com/foo": "example.com/foo v1.0.0 v1.1.0\n",
			"example.com/bar": "example.com/bar v0.9.0\n",
		}[c.Argv[len(c.Argv)-1]], nil
	}
	if err := SeedLibraries(run, root, proxy, workDir, []string{"example.com/foo", "example.com/bar"}, func(string, ...any) {}); err != nil {
		t.Fatalf("SeedLibraries: %v", err)
	}
	wantCmds := []string{
		"go list -m -versions example.com/foo",
		"go mod download example.com/foo@v1.0.0",
		"go mod download example.com/foo@v1.1.0",
		"go list -m -versions example.com/bar",
		"go mod download example.com/bar@v0.9.0",
	}
	wantEnv := "GOMODCACHE=" + root + "/" + cachevol.SeedModuleCacheDir + " GOPROXY=" + proxy + " GOPRIVATE=gt.local GONOPROXY=none GONOSUMDB=gt.local GOFLAGS=-modcacherw"
	if len(calls) != len(wantCmds) {
		t.Fatalf("ran %d commands, want %d", len(calls), len(wantCmds))
	}
	for i, c := range calls {
		if got := strings.Join(c.Argv, " "); got != wantCmds[i] {
			t.Errorf("command %d = %q, want %q", i, got, wantCmds[i])
		}
		if c.Dir != workDir || c.UID != -1 || c.GID != -1 || strings.Join(c.Env, " ") != wantEnv {
			t.Errorf("command %d dir/uid/gid = %q/%d/%d, or an environment other than the claim's", i, c.Dir, c.UID, c.GID)
		}
	}
}

func TestSeedLibrariesFailsLoud(t *testing.T) {
	t.Parallel()
	const module = "example.com/foo"
	tests := []struct {
		name, root, proxy string
		modules           []string
		reply             func(SeedCmd) (string, error)
		want              string
	}{
		{"empty root", "", "p", []string{module}, nil, "root"},
		{"empty proxy", "/cache", "", []string{module}, nil, "proxy"},
		{"empty module list", "/cache", "p", nil, nil, "module list"},
		{"list fails", "/cache", "p", []string{module}, func(SeedCmd) (string, error) { return "", errors.New("boom") }, module},
		{"empty list", "/cache", "p", []string{module}, func(SeedCmd) (string, error) { return module + "\n", nil }, module},
		{"download fails", "/cache", "p", []string{module}, func(c SeedCmd) (string, error) {
			if c.Argv[1] == "list" {
				return module + " v1.0.0\n", nil
			}
			return "", errors.New("boom")
		}, module + "@v1.0.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			run := func(c SeedCmd) (string, error) {
				if tt.reply == nil {
					t.Fatalf("ran %q, want no command", strings.Join(c.Argv, " "))
				}
				return tt.reply(c)
			}
			err := SeedLibraries(run, tt.root, tt.proxy, "/work", tt.modules, func(string, ...any) {})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error %v does not name %q", err, tt.want)
			}
		})
	}
}

func TestSeedLibrariesErrorsCarryTheChildOutput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, out, want string
		list            bool
	}{
		{"list fails", "go: module lookup disabled\n", "go: module lookup disabled", true},
		{"download fails", "go: proxy refused the module\n", "go: proxy refused the module", false},
		{"long", "head" + strings.Repeat("x", 500) + "tail", "tail", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			run := func(c SeedCmd) (string, error) {
				if c.Argv[1] == "list" && !tt.list {
					return "example.com/foo v1.0.0\n", nil
				}
				return tt.out, errors.New("exit status 1")
			}
			if err := SeedLibraries(run, "/cache", "p", "/work", []string{"example.com/foo"}, func(string, ...any) {}); err == nil || !strings.Contains(err.Error(), tt.want) || (len(tt.out) > seedOutputTailLimit && strings.Contains(err.Error(), tt.out[:len(tt.out)-seedOutputTailLimit])) {
				t.Fatalf("error %v does not hold %q cut to its end", err, tt.want)
			}
		})
	}
}
