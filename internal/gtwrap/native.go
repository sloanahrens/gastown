package gtwrap

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// nativeBdTool and nativeGtTool are the tools whose subcommands are narrowed: bd
// to hooks run, and gt to the host command set below.
const (
	nativeBdTool = "bd"
	nativeGtTool = "gt"
)

// gtHostCommands are the gt command paths that run on the Mac because each needs
// state only the Mac has, which the daemon pod would answer with its own paths or
// refuse. town forward plist prints the launchd job whose log paths are under the
// Mac's ~/gt/daemon. maint plan reads the Mac's Docker contexts, worktrees,
// backups and disk, and maint apply changes them, so it runs in the caller's
// directory with the caller's whole environment and acts on the caller's town
// (gt-aea89k). town runner roll and town runner resize change the gate runner on
// the control cluster from the Mac, whose kubeconfig reaches it, rather than from
// the daemon pod, which would use the pod's own kubeconfig (gt-3xtvjx). The
// reboot-recovery commands run where the Mac's VMs, colima and launchctl are:
// town vms start brings the VMs up with colima, docker and kubectl and reads the
// Mac user's Lima state (gt-czoguq); town vms plist renders the launchd job that
// runs it at load, naming the Mac's gt binary, home and log for the overseer to
// load with launchctl (gt-6111kv); and town reboot-check reads the Mac's VMs,
// processes, Docker, cluster and registry without changing anything (gt-9lciim).
// town vms start and town reboot-check also refuse inside a pod by themselves.
// The six deployer commands need the Mac's users and files the same way: town
// deployer csr writes the deployer user's client key and prints its signing
// request, and town deployer kubeconfig stores the signed certificate and writes
// the kubeconfig beside the key, both only in a directory owned by that user
// (gt-5wyd9y, gt-1n7lhr); town deployer admin-check reads the host's admin
// kubeconfig, $KUBECONFIG else $HOME/.kube/config (gt-jqwtzl); town deployer
// request writes a plan,
// apply or rollback request into the inbox the deployer's LaunchDaemon reads
// (gt-v5dblz); town deployer snapshot reads the Mac town's render record, image
// values, secrets manifest and daemon environment to write the deployer's plan
// inputs (gt-iumpun); and town deployer serve is the run that LaunchDaemon
// starts on WatchPaths, so without the entry the Mac's gt would send it into the
// daemon pod (gt-fqsb68). csr, kubeconfig, admin-check, request and snapshot
// also refuse inside a pod by themselves. town cluster preflight checks the
// rendered cluster directory and the kubeconfig, both on the Mac, so it runs
// there rather than in the daemon pod (gt-5g3oev). tap guard dangerous-command
// runs before every shell command as the Claude Code PreToolUse hook, so it must
// answer while the daemon pod is down (reboot stop, roll) and it judges paths on
// the Mac where the command runs (gt-l0yor4). town cluster render and town cluster
// drift run on the Mac when the call's first flag is --cluster gt-sbx, because the
// gt-sbx render record, the render inputs it names and the sandbox kubeconfig are
// on the Mac. Any other flag order reaches the daemon pod, which refuses as it
// does today (gt-tryh7p). town cluster credentials --cluster gt-sbx needs the
// sandbox VM's Docker on the Mac and writes its kubeconfig to a Mac path, so it
// runs there in either flag form (gt-8y907m).
var gtHostCommands = []string{
	"town forward plist",
	"maint plan",
	"maint apply",
	"town runner roll",
	"town runner resize",
	"town vms start",
	"town vms plist",
	"town reboot-check",
	"town deployer csr",
	"town deployer kubeconfig",
	"town deployer admin-check",
	"town deployer request",
	"town deployer snapshot",
	"town deployer serve",
	"town cluster preflight",
	"town cluster render --cluster gt-sbx",
	"town cluster render --cluster=gt-sbx",
	"town cluster drift --cluster gt-sbx",
	"town cluster drift --cluster=gt-sbx",
	"town cluster credentials --cluster gt-sbx",
	"town cluster credentials --cluster=gt-sbx",
	"tap guard dangerous-command",
}

// Native is a tool the config runs on the Mac instead of in the daemon image. The
// Mac has what the image does not: the tool's own credentials, the caller's
// worktree, and the host's Docker contexts and file paths. A call it covers never
// reaches the target.
type Native struct {
	// Tool is the tool the entry is for. Its config key is native.<Tool>.
	Tool string
	// Path is the tool's binary on the Mac. It must be absolute.
	Path string
	// Subcommands are command paths: one or more words the call's arguments must
	// open with. Any other call of the tool reaches the target.
	Subcommands []string
}

// Covers reports whether a call of the tool with args runs natively. For bd, only
// "hooks run" is native, since the beads git hooks read the Mac's files. For gt,
// only a path in the host command set runs natively, so a gt entry cannot make
// any other call native; every other gt call reaches the target.
func (n Native) Covers(args []string) bool {
	switch n.Tool {
	case nativeBdTool:
		return len(args) > 1 && args[0] == "hooks" && args[1] == "run" && slices.Contains(n.Subcommands, "hooks")
	case nativeGtTool:
		return coversAny(args, n.Subcommands, GTHostCommand)
	}
	return coversAny(args, n.Subcommands, nil)
}

// coversAny reports whether args opens with one of paths, where path passes
// allowed when it is set.
func coversAny(args, paths []string, allowed func(string) bool) bool {
	for _, path := range paths {
		if allowed != nil && !allowed(path) {
			continue
		}
		if opensWith(args, path) {
			return true
		}
	}
	return false
}

// opensWith reports whether args opens with the words of path. A path of no words
// covers nothing, so an empty entry runs no call.
func opensWith(args []string, path string) bool {
	words := strings.Fields(path)
	if len(words) == 0 || len(args) < len(words) {
		return false
	}
	return slices.Equal(args[:len(words)], words)
}

// GTHostCommand reports whether path is a gt command path that runs on the Mac.
func GTHostCommand(path string) bool {
	return slices.Contains(gtHostCommands, path)
}

// GTHostCommandList renders the gt host command set for a refusal that names it.
func GTHostCommandList() string {
	return strings.Join(gtHostCommands, ", ")
}

// MissingHostCommands returns, in the order of gtHostCommands, every gt host
// command that listed does not hold, as a fresh slice.
func MissingHostCommands(listed []string) []string {
	missing := make([]string, 0)
	for _, cmd := range gtHostCommands {
		if !slices.Contains(listed, cmd) {
			missing = append(missing, cmd)
		}
	}
	return missing
}

// Check reports why Path cannot run: it is empty, relative, unreadable, or not an
// executable file. The reason names the config key, so the operator can find it.
// A call a Check refuses never falls back to the target, since the target would
// read the wrong tree.
func (n Native) Check(stat func(string) (fs.FileInfo, error)) error {
	key := fmt.Sprintf("native.%s.path", n.Tool)
	switch {
	case n.Path == "":
		return fmt.Errorf("gtwrap: %s is empty in the target config file; set it to the absolute path of the %s binary on this Mac", key, n.Tool)
	case !filepath.IsAbs(n.Path):
		return fmt.Errorf("gtwrap: %s %q is relative; set it to an absolute path", key, n.Path)
	}
	info, err := stat(n.Path)
	if err != nil {
		return fmt.Errorf("gtwrap: %s %q cannot be read: %w", key, n.Path, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("gtwrap: %s %q is not an executable file", key, n.Path)
	}
	return nil
}

// CheckNotSelf refuses a Path that is the wrapper running now, which would run
// itself and never stop, or a wrapper it cannot find or read to compare
// (gt-qq5kv4 cutover 7); Check has already passed, so Path is an absolute,
// readable file.
func (n Native) CheckNotSelf(stat func(string) (fs.FileInfo, error), executable func() (string, error)) error {
	key := fmt.Sprintf("native.%s.path", n.Tool)
	if executable == nil {
		return fmt.Errorf("gtwrap: %s %q cannot be compared with this wrapper: no way to find it", key, n.Path)
	}
	self, err := executable()
	if err != nil {
		return fmt.Errorf("gtwrap: %s %q cannot be compared with this wrapper: find it: %w", key, n.Path, err)
	}
	selfInfo, err := stat(self)
	if err != nil {
		return fmt.Errorf("gtwrap: %s %q cannot be compared with this wrapper: read %s: %w", key, n.Path, self, err)
	}
	pathInfo, err := stat(n.Path)
	if err != nil {
		return fmt.Errorf("gtwrap: %s %q cannot be read: %w", key, n.Path, err)
	}
	if os.SameFile(selfInfo, pathInfo) {
		return fmt.Errorf("gtwrap: %s %q is this wrapper itself and would run it again; point it at the real %s", key, n.Path, n.Tool)
	}
	return nil
}

// Process runs a native call on the Mac. The real one is OSProcess; a test
// records the call.
type Process interface {
	// Run runs argv with the caller's stdin, stdout and stderr attached, in dir,
	// with env as its whole environment, and returns the status it exited with.
	// An error means it did not run at all.
	Run(argv []string, env []string, dir string) (exit int, err error)
}

// OSProcess runs argv on the host. The environment is passed through whole: the
// pod filters of Plan do not apply to a native call.
type OSProcess struct{}

// Run runs argv with the wrapper's own stdin, stdout and stderr.
func (OSProcess) Run(argv []string, env []string, dir string) (int, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return exitStatus(cmd.Run())
}
