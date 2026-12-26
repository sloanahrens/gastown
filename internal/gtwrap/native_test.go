package gtwrap

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// statFiles answers stat from a map of path to file mode; a missing path is
// fs.ErrNotExist.
func statFiles(files map[string]os.FileMode) func(string) (fs.FileInfo, error) {
	return func(path string) (fs.FileInfo, error) {
		mode, ok := files[path]
		if !ok {
			return nil, &fs.PathError{Op: "stat", Path: path, Err: fs.ErrNotExist}
		}
		return fakeInfo{name: filepath.Base(path), mode: mode}, nil
	}
}

func TestNativeCoversOnlyItsSubcommands(t *testing.T) {
	t.Parallel()
	n := Native{Tool: "om", Path: "/usr/local/bin/om", Subcommands: []string{"review"}}
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "review", args: []string{"review", "-base", "origin/main"}, want: true},
		{name: "status", args: []string{"status"}, want: false},
		{name: "no arguments", args: nil, want: false},
		{name: "review named after a flag", args: []string{"--json", "review"}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := n.Covers(tt.args); got != tt.want {
				t.Fatalf("Covers(%q) = %v, want %v", tt.args, got, tt.want)
			}
		})
	}
}

func TestNativeCoversGtHostCommands(t *testing.T) {
	t.Parallel()
	n := Native{Tool: "gt", Path: "/usr/local/bin/gt", Subcommands: gtHostCommands}
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "town forward plist", args: []string{"town", "forward", "plist"}, want: true},
		{name: "town forward plist with flags", args: []string{"town", "forward", "plist", "--service", "dashboard", "--port", "8080"}, want: true},
		{name: "the town forward group alone", args: []string{"town", "forward"}, want: false},
		{name: "town state", args: []string{"town", "state"}, want: false},
		{name: "pool show", args: []string{"pool", "show"}, want: false},
		{name: "status", args: []string{"status"}, want: false},
		{name: "maint plan", args: []string{"maint", "plan"}, want: true},
		{name: "maint apply", args: []string{"maint", "apply", "baks"}, want: true},
		{name: "maint plan nodes", args: []string{"maint", "plan", "nodes"}, want: true},
		{name: "maint plan colima", args: []string{"maint", "plan", "colima"}, want: true},
		{name: "maint plan registry", args: []string{"maint", "plan", "registry"}, want: true},
		{name: "maint plan sizes", args: []string{"maint", "plan", "sizes"}, want: true},
		{name: "maint apply with no target", args: []string{"maint", "apply"}, want: true},
		{name: "maint apply worktree", args: []string{"maint", "apply", "worktree"}, want: true},
		{name: "maint plan baks", args: []string{"maint", "plan", "baks"}, want: true},
		{name: "the maint group alone", args: []string{"maint"}, want: false},
		{name: "an unknown maint leaf", args: []string{"maint", "report"}, want: false},
		{name: "town runner roll", args: []string{"town", "runner", "roll"}, want: true},
		{name: "town runner roll with flags", args: []string{"town", "runner", "roll", "--dry-run", "--landing-wait", "5m"}, want: true},
		{name: "town runner resize", args: []string{"town", "runner", "resize", "--dind-cpu", "12"}, want: true},
		{name: "town runner resize with millicores", args: []string{"town", "runner", "resize", "--dind-cpu", "6000m"}, want: true},
		{name: "the town runner group alone", args: []string{"town", "runner"}, want: false},
		{name: "an unlisted town runner leaf", args: []string{"town", "runner", "logs"}, want: false},
		{name: "an unlisted town subcommand", args: []string{"town", "status"}, want: false},
		{name: "town cluster preflight", args: []string{"town", "cluster", "preflight"}, want: true},
		{name: "town cluster preflight with flags", args: []string{"town", "cluster", "preflight", "--dry-run"}, want: true},
		{name: "town cluster render", args: []string{"town", "cluster", "render"}, want: false},
		{name: "town cluster render --cluster gt-sbx", args: []string{"town", "cluster", "render", "--cluster", "gt-sbx"}, want: true},
		{name: "town cluster render --cluster=gt-sbx", args: []string{"town", "cluster", "render", "--cluster=gt-sbx"}, want: true},
		{name: "town cluster drift --cluster gt-sbx", args: []string{"town", "cluster", "drift", "--cluster", "gt-sbx"}, want: true},
		{name: "town cluster drift --cluster=gt-sbx", args: []string{"town", "cluster", "drift", "--cluster=gt-sbx"}, want: true},
		{name: "town cluster drift --cluster gt-sbx with trailing flags", args: []string{"town", "cluster", "drift", "--cluster", "gt-sbx", "--exec-via", "x"}, want: true},
		{name: "town cluster drift alone", args: []string{"town", "cluster", "drift"}, want: false},
		{name: "town cluster drift --cluster gt-control", args: []string{"town", "cluster", "drift", "--cluster", "gt-control"}, want: false},
		{name: "town cluster render --cluster gt-control", args: []string{"town", "cluster", "render", "--cluster", "gt-control"}, want: false},
		{name: "town cluster drift with another flag before --cluster gt-sbx", args: []string{"town", "cluster", "drift", "--exec-via", "x", "--cluster", "gt-sbx"}, want: false},
		{name: "the town cluster group alone", args: []string{"town", "cluster"}, want: false},
		{name: "tap guard dangerous-command", args: []string{"tap", "guard", "dangerous-command"}, want: true},
		{name: "tap guard dangerous-command with a trailing argument", args: []string{"tap", "guard", "dangerous-command", "--json"}, want: true},
		{name: "tap guard polecat-paths", args: []string{"tap", "guard", "polecat-paths"}, want: false},
		{name: "the tap guard group alone", args: []string{"tap", "guard"}, want: false},
		{name: "no arguments", args: nil, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := n.Covers(tt.args); got != tt.want {
				t.Fatalf("Covers(%q) = %v, want %v", tt.args, got, tt.want)
			}
		})
	}
}

// TestGTHostCommandRebootRecovery shows the reboot-recovery commands run on the
// Mac and the commands the set held before them still do, while a group alone
// does not.
func TestGTHostCommandRebootRecovery(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "town vms start", path: "town vms start", want: true},
		{name: "town vms plist", path: "town vms plist", want: true},
		{name: "town reboot-check", path: "town reboot-check", want: true},
		{name: "town forward plist", path: "town forward plist", want: true},
		{name: "maint plan", path: "maint plan", want: true},
		{name: "maint apply", path: "maint apply", want: true},
		{name: "the town vms group alone", path: "town vms", want: false},
		{name: "town vms stop", path: "town vms stop", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := GTHostCommand(tt.path); got != tt.want {
				t.Fatalf("GTHostCommand(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

// TestGTHostCommandDeployer shows the six deployer commands run on the Mac and
// the commands the set held before them still do, while the group alone does not.
func TestGTHostCommandDeployer(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "town deployer csr", path: "town deployer csr", want: true},
		{name: "town deployer kubeconfig", path: "town deployer kubeconfig", want: true},
		{name: "town deployer admin-check", path: "town deployer admin-check", want: true},
		{name: "town deployer request", path: "town deployer request", want: true},
		{name: "town deployer snapshot", path: "town deployer snapshot", want: true},
		{name: "town deployer serve", path: "town deployer serve", want: true},
		{name: "the town deployer group alone", path: "town deployer", want: false},
		{name: "an unlisted town deployer leaf", path: "town deployer status", want: false},
		{name: "town forward plist", path: "town forward plist", want: true},
		{name: "maint plan", path: "maint plan", want: true},
		{name: "maint apply", path: "maint apply", want: true},
		{name: "town runner roll", path: "town runner roll", want: true},
		{name: "town runner resize", path: "town runner resize", want: true},
		{name: "town vms start", path: "town vms start", want: true},
		{name: "town vms plist", path: "town vms plist", want: true},
		{name: "town reboot-check", path: "town reboot-check", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := GTHostCommand(tt.path); got != tt.want {
				t.Fatalf("GTHostCommand(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

// TestGTHostCommandClusterCredentials shows the gt-sbx credentials call runs on the
// Mac in both flag forms, while the call without the flag and the control cluster
// call stay in the pod.
func TestGTHostCommandClusterCredentials(t *testing.T) {
	t.Parallel()
	tests := []struct {
		path string
		want bool
	}{
		{path: "town cluster credentials --cluster gt-sbx", want: true},
		{path: "town cluster credentials --cluster=gt-sbx", want: true},
		{path: "town cluster credentials", want: false},
		{path: "town cluster credentials --cluster control", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			t.Parallel()
			if got := GTHostCommand(tt.path); got != tt.want {
				t.Fatalf("GTHostCommand(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

// TestMissingHostCommands shows a list holding every host command lacks none,
// one lacking two is told those two in gtHostCommands order, an empty list is
// told all, and a returned slice never shares storage with gtHostCommands.
func TestMissingHostCommands(t *testing.T) {
	t.Parallel()
	without := func(drop ...string) []string {
		listed := make([]string, 0, len(gtHostCommands))
		for _, cmd := range gtHostCommands {
			if !slices.Contains(drop, cmd) {
				listed = append(listed, cmd)
			}
		}
		return listed
	}
	tests := []struct {
		name   string
		listed []string
		want   []string
	}{
		{name: "every host command listed", listed: without(), want: nil},
		{name: "two missing", listed: without("maint apply", "town deployer request"), want: []string{"maint apply", "town deployer request"}},
		{name: "empty list", listed: nil, want: gtHostCommands},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			want := slices.Clone(tt.want)
			got := MissingHostCommands(tt.listed)
			if !slices.Equal(got, want) {
				t.Fatalf("MissingHostCommands(%q) = %q, want %q", tt.listed, got, want)
			}
			if len(got) > 0 {
				got[0] = "mutated"
				if again := MissingHostCommands(tt.listed); !slices.Equal(again, want) {
					t.Fatalf("MissingHostCommands(%q) after mutating a result = %q, want %q", tt.listed, again, want)
				}
			}
		})
	}
}

func TestNativeGtEntryCannotNameAPathOutsideTheHostSet(t *testing.T) {
	t.Parallel()
	n := Native{Tool: "gt", Path: "/usr/local/bin/gt", Subcommands: []string{"status"}}
	if n.Covers([]string{"status"}) {
		t.Fatal("Covers(status) = true, want false for a gt entry outside the host command set")
	}
}

func TestNativeCoversBdHooksRunOnly(t *testing.T) {
	t.Parallel()
	n := Native{Tool: "bd", Path: "/usr/local/bin/bd", Subcommands: []string{"hooks"}}
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "hooks run", args: []string{"hooks", "run", "pre-commit"}, want: true},
		{name: "hooks list", args: []string{"hooks", "list"}, want: false},
		{name: "hooks alone", args: []string{"hooks"}, want: false},
		{name: "show", args: []string{"show", "x"}, want: false},
		{name: "run named after hooks", args: []string{"run", "hooks"}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := n.Covers(tt.args); got != tt.want {
				t.Fatalf("Covers(%q) = %v, want %v", tt.args, got, tt.want)
			}
		})
	}
}

func TestNativeCheckRefusesAPathThatCannotRun(t *testing.T) {
	t.Parallel()
	exe := filepath.Join(t.TempDir(), "om")
	plain := filepath.Join(t.TempDir(), "om")
	tests := []struct {
		name    string
		path    string
		files   map[string]os.FileMode
		wantErr bool
	}{
		{name: "runnable file", path: exe, files: map[string]os.FileMode{exe: 0o755}},
		{name: "empty path", path: "", wantErr: true},
		{name: "relative path", path: "bin/om", files: map[string]os.FileMode{"bin/om": 0o755}, wantErr: true},
		{name: "missing file", path: exe, wantErr: true},
		{name: "not executable", path: plain, files: map[string]os.FileMode{plain: 0o644}, wantErr: true},
		{name: "a directory", path: exe, files: map[string]os.FileMode{exe: fs.ModeDir | 0o755}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			n := Native{Tool: "om", Path: tt.path, Subcommands: []string{"review"}}
			err := n.Check(statFiles(tt.files))
			if (err != nil) != tt.wantErr {
				t.Fatalf("Check() = %v, want an error: %v", err, tt.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), "native.om.path") {
				t.Fatalf("Check() error %q does not name the config key", err)
			}
		})
	}
}

func TestNativeCheckReportsAStatFailure(t *testing.T) {
	t.Parallel()
	n := Native{Tool: "om", Path: "/opt/om", Subcommands: []string{"review"}}
	boom := errors.New("permission denied")
	err := n.Check(func(string) (fs.FileInfo, error) { return nil, boom })
	if !errors.Is(err, boom) {
		t.Fatalf("Check() = %v, want the stat error to be carried", err)
	}
}

func TestNativeRefusesItself(t *testing.T) {
	t.Parallel()
	// The wrapper is the test binary, a real executable; the other file is the
	// system shell, a different one. Neither is written by the test.
	dir := t.TempDir()
	wrapper, err := os.Executable()
	if err != nil {
		t.Fatalf("find the test binary: %v", err)
	}
	const other = "/bin/sh"
	link := filepath.Join(dir, "om-link")
	if err := os.Symlink(wrapper, link); err != nil {
		t.Fatalf("symlink the wrapper: %v", err)
	}
	hard := filepath.Join(dir, "om-hard")
	if err := os.Link(wrapper, hard); err != nil {
		t.Fatalf("link the wrapper: %v", err)
	}
	self := func() (string, error) { return wrapper, nil }

	for name, path := range map[string]string{"the same path": wrapper, "a symlink to it": link, "a hard link of it": hard} {
		t.Run("refuses "+name, func(t *testing.T) {
			t.Parallel()
			err := Native{Tool: "om", Path: path}.CheckNotSelf(os.Stat, self)
			if err == nil || !strings.Contains(err.Error(), "native.om.path") || !strings.Contains(err.Error(), "is this wrapper itself") {
				t.Fatalf("CheckNotSelf = %v, want a refusal naming native.om.path and the wrapper", err)
			}
		})
	}
	t.Run("accepts another file", func(t *testing.T) {
		t.Parallel()
		if err := (Native{Tool: "om", Path: other}).CheckNotSelf(os.Stat, self); err != nil {
			t.Fatalf("CheckNotSelf = %v, want nil for a different file", err)
		}
	})
	boom := errors.New("boom")
	for name, tc := range map[string]struct {
		executable func() (string, error)
		stat       func(string) (fs.FileInfo, error)
	}{
		"no way to find the wrapper": {executable: nil, stat: os.Stat},
		"the wrapper not found":      {executable: func() (string, error) { return "", boom }, stat: os.Stat},
		"the wrapper unreadable":     {executable: self, stat: func(p string) (fs.FileInfo, error) { return nil, boom }},
	} {
		t.Run("refuses when "+name, func(t *testing.T) {
			t.Parallel()
			err := Native{Tool: "om", Path: other}.CheckNotSelf(tc.stat, tc.executable)
			if err == nil || !strings.Contains(err.Error(), "cannot be compared") {
				t.Fatalf("CheckNotSelf = %v, want a refusal: unknown is not different", err)
			}
		})
	}
}
