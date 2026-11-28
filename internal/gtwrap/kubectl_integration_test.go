//go:build integration

package gtwrap

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/manifestdata"
)

// TestIntegrationKubernetesTargetReachesTheDaemonPod drives the kubernetes target
// through the real kubectl against the control cluster. It reads a live cluster,
// so it runs only when GT_TEST_K8S=1 and skips otherwise.
func TestIntegrationKubernetesTargetReachesTheDaemonPod(t *testing.T) {
	if os.Getenv("GT_TEST_K8S") != "1" {
		t.Skip("GT_TEST_K8S is not 1, so the control cluster is not reached")
	}
	var note bytes.Buffer
	// The live target runs from the town root on this Mac, which the Deployment
	// mounts at the same path inside the pod, so the wrapper rewrites nothing.
	town := manifestdata.PodTownRoot
	k := Kubectl{
		Town:       town,
		Context:    kubeContext,
		Namespace:  kubeNamespace,
		Deployment: kubeDeploy,
		Container:  kubeContainer,
		Tool:       "gt",
		Shell:      OSShell{},
		LookPath:   exec.LookPath,
		Note:       &note,
	}
	diag, err := k.Doctor()
	if err != nil {
		t.Fatalf("Doctor = %v", err)
	}
	if diag.Rung != RungExec {
		t.Fatalf("the doctor reports rung %s, want exec: %s", diag.Rung, diag.Reason)
	}
	// A directory the pod lacks runs in the nearest existing ancestor, the town
	// root, and the tool is told the caller's Mac directory there.
	missing := filepath.Join(town, "gt-wrap-integration-missing")
	exit, err := k.Launch(Call{Argv: []string{"sh", "-c", `test "$GT_CALLER_CWD" = "$1"`, "sh", missing}, Dir: missing})
	if err != nil || exit != 0 {
		t.Fatalf("a call from a missing directory = %d, %v; want 0, nil with GT_CALLER_CWD naming it", exit, err)
	}
	exit, err = k.Launch(Call{Argv: []string{"gt", "status", "--line"}, Dir: town})
	if err != nil || exit != 0 {
		t.Fatalf("gt status --line through the kubernetes target = %d, %v; want 0, nil", exit, err)
	}
}

// TestIntegrationPodWalkUpScriptRun runs podWalkUpScript under the real sh, in a town
// root the test owns, so each refusal and the tool's own status come from the shell
// itself. The unit tier's fake pod stands in for the tool with a no-op, so it cannot
// give the tool an exit status. The revision rows run the record step the unit tier
// cannot: it writes files, and the fake pod's shell writes none.
func TestIntegrationPodWalkUpScriptRun(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatalf("sh is not on PATH: %v", err)
	}
	// A fixed PATH keeps the run hermetic: dirname and the rest come from the system
	// directories, not from the developer's shell.
	const hostPath = "/usr/bin:/bin"
	root := t.TempDir()
	absent := filepath.Join(t.TempDir(), "absent")
	gastown := filepath.Join(root, "gastown")
	locked := filepath.Join(root, "locked")
	for _, dir := range []string{gastown, locked} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	// A directory the shell cannot enter. The cleanup restores it before the
	// temporary directory is removed, since removal lists the directory.
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatalf("chmod %s: %v", locked, err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(locked, 0o755); err != nil {
			t.Errorf("restore %s: %v", locked, err)
		}
	})

	// report prints the directory the tool started in and its GT_CALLER_CWD, so a
	// row reads where the tool ran and what it was told.
	report := []string{sh, "-c", `pwd; echo "${GT_CALLER_CWD-unset}"`}
	// noop is a tool that succeeds and prints nothing.
	noop := []string{sh, "-c", "exit 0"}
	// Each revision row owns its town root, so no row reads a revision an earlier
	// one wrote.
	revRoots := []string{t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()}
	revisionFile := func(root string) string {
		return filepath.Join(root, manifestdata.WrapperRevisionFile)
	}
	// writeFile makes the file's directory, writes text there and stats the file.
	writeFile := func(t *testing.T, path, text string) os.FileInfo {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", path, err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		return info
	}
	tests := []struct {
		name         string
		root         string
		target       string
		caller       string
		path         string
		tool         []string
		needsNonRoot bool
		wantExit     int
		wantOut      string
		wantErr      string
		oneLine      bool
		// The revision rows: the fourth parameter and what the record step writes.
		revision     string
		setup        func(t *testing.T, root string) os.FileInfo // the revision file before the run
		wantText     string                                      // the revision file's exact text after the run
		wantNoFile   bool
		wantSame     bool
		wantDirEmpty bool
	}{
		{
			name: "a missing directory walks to its nearest ancestor", root: root,
			target: gastown + "/crew/x", caller: "/Users/user/gt/gastown/crew/x", path: hostPath, tool: report,
			wantExit: 0, wantOut: gastown + "\n/Users/user/gt/gastown/crew/x\n",
		},
		{
			name: "a directory that maps to itself keeps the environment", root: root,
			target: gastown, caller: gastown, path: hostPath, tool: report,
			wantExit: 0, wantOut: gastown + "\nunset\n",
		},
		{
			name: "a tool exit status passes through", root: root,
			target: gastown, caller: gastown, path: hostPath, tool: []string{sh, "-c", "exit 3"},
			wantExit: 3,
		},
		{
			name: "a target outside the root is refused", root: root,
			target: filepath.Dir(root) + "/elsewhere", caller: "/Users/user/Documents/scratch", path: hostPath, tool: report,
			wantExit: 125, wantErr: "is not under the pod town root", oneLine: true,
		},
		{
			name: "a relative target is refused", root: root,
			target: "gastown/crew/x", caller: "/Users/user/Documents/scratch", path: hostPath, tool: report,
			wantExit: 125, wantErr: "is not under the pod town root", oneLine: true,
		},
		{
			name: "an empty target is refused", root: root,
			target: "", caller: "/Users/user/Documents/scratch", path: hostPath, tool: report,
			wantExit: 125, wantErr: "is not under the pod town root", oneLine: true,
		},
		{
			name: "a target with a .. step is refused", root: root,
			target: gastown + "/../gastown/crew/x", caller: "/Users/user/Documents/scratch", path: hostPath, tool: report,
			wantExit: 125, wantErr: "has a .. step", oneLine: true,
		},
		{
			name: "an absent town root is refused and names it", root: absent,
			target: absent + "/gastown/crew/x", caller: "/Users/user/Documents/scratch", path: hostPath, tool: report,
			wantExit: 125, wantErr: "the pod town root " + absent + " is not a directory", oneLine: true,
		},
		{
			name: "a missing dirname ends the walk instead of looping", root: root,
			target: gastown + "/crew/x", caller: "/Users/user/Documents/scratch", path: t.TempDir(), tool: report,
			wantExit: 125, wantErr: "no directory at or above " + gastown + "/crew/x is in the pod",
		},
		{
			name: "a directory the shell cannot enter is refused and named", root: root,
			target: locked, caller: locked, path: hostPath, tool: report, needsNonRoot: true,
			wantExit: 125, wantErr: "cannot enter " + locked, oneLine: true,
		},
		{
			name: "a revision that differs from the file is written", root: revRoots[0],
			revision: "dd9f2b7", target: revRoots[0], caller: "/Users/user/gt", path: hostPath, tool: noop,
			wantExit: 0, wantText: "dd9f2b7\n",
		},
		{
			name: "an empty revision writes nothing", root: revRoots[1],
			target: revRoots[1], caller: "/Users/user/gt", path: hostPath, tool: noop,
			wantExit: 0, wantNoFile: true,
		},
		{
			name: "a revision already on file keeps the same file", root: revRoots[2],
			revision: "dd9f2b7", target: revRoots[2], caller: "/Users/user/gt", path: hostPath, tool: noop,
			setup: func(t *testing.T, root string) os.FileInfo {
				return writeFile(t, revisionFile(root), "dd9f2b7\n")
			},
			wantExit: 0, wantSame: true, wantText: "dd9f2b7\n",
		},
		{
			name: "an unmakeable revision directory prints one line and keeps the tool's status", root: revRoots[3],
			revision: "dd9f2b7", target: revRoots[3], caller: "/Users/user/gt", path: hostPath, tool: []string{sh, "-c", "exit 3"},
			setup: func(t *testing.T, root string) os.FileInfo {
				// A file where gt-wrap's directory goes makes mkdir -p fail.
				writeFile(t, filepath.Join(root, ".runtime", "gt-wrap"), "not a directory")
				return nil
			},
			wantExit: 3, wantErr: "the wrapper revision was not recorded", wantNoFile: true, oneLine: true,
		},
		{
			name: "a directory at the revision path prints one line and receives no file", root: revRoots[4],
			revision: "dd9f2b7", target: revRoots[4], caller: "/Users/user/gt", path: hostPath, tool: []string{sh, "-c", "exit 3"},
			setup: func(t *testing.T, root string) os.FileInfo {
				if err := os.MkdirAll(revisionFile(root), 0o755); err != nil {
					t.Fatalf("mkdir at the revision path: %v", err)
				}
				return nil
			},
			wantExit: 3, wantErr: "the wrapper revision was not recorded", wantDirEmpty: true, oneLine: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.needsNonRoot && os.Geteuid() == 0 {
				t.Skip("a root user enters a directory without search permission, so the refusal cannot be reached")
			}
			var before os.FileInfo
			if tt.setup != nil {
				before = tt.setup(t, tt.root)
			}
			argv := append([]string{"-c", podWalkUpScript, "sh", tt.target, tt.root, tt.caller, tt.revision}, tt.tool...)
			cmd := exec.Command(sh, argv...)
			cmd.Env = []string{"PATH=" + tt.path}
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			exit := 0
			if err := cmd.Run(); err != nil {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) {
					t.Fatalf("sh did not run: %v", err)
				}
				exit = exitErr.ExitCode()
			}
			if exit != tt.wantExit {
				t.Fatalf("exit = %d, want %d; stderr %q", exit, tt.wantExit, stderr.String())
			}
			if stdout.String() != tt.wantOut {
				t.Fatalf("stdout = %q, want %q", stdout.String(), tt.wantOut)
			}
			if tt.wantErr != "" && !strings.Contains(stderr.String(), tt.wantErr) {
				t.Fatalf("stderr %q does not contain %q", stderr.String(), tt.wantErr)
			}
			if tt.oneLine && strings.Contains(strings.TrimSuffix(stderr.String(), "\n"), "\n") {
				t.Fatalf("the refusal is more than one line: %q", stderr.String())
			}
			if tt.wantText != "" {
				text, err := os.ReadFile(revisionFile(tt.root))
				if err != nil || string(text) != tt.wantText {
					t.Fatalf("the revision file holds %q, want %q: %v", text, tt.wantText, err)
				}
			}
			if tt.wantNoFile {
				if _, err := os.ReadFile(revisionFile(tt.root)); err == nil {
					t.Fatal("a revision file is readable after a call that should write none")
				}
			}
			if tt.wantSame {
				after, err := os.Stat(revisionFile(tt.root))
				if err != nil {
					t.Fatalf("stat the revision file after the run: %v", err)
				}
				if !os.SameFile(before, after) {
					t.Fatal("the already-recorded revision was rewritten instead of kept")
				}
			}
			if tt.wantDirEmpty {
				entries, err := os.ReadDir(revisionFile(tt.root))
				if err != nil {
					t.Fatalf("reading the directory at the revision path: %v", err)
				}
				if len(entries) != 0 {
					t.Fatalf("the directory at the revision path holds %d entries, want none", len(entries))
				}
			}
		})
	}
}
