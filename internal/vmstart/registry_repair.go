package vmstart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// limaHome is where Lima keeps every profile's state, the LIMA_HOME limactl
// reads. It is relative to the home directory RepairRegistry takes rather than
// reads, so a test needs no file.
var limaHome = filepath.Join(".colima", "_lima")

// controlLimaDir is where the colima-gt-control profile keeps the control
// socket its ssh forwards were opened on. It is relative to the home directory
// RepairRegistry takes rather than reads, so a test needs no file.
var controlLimaDir = filepath.Join(limaHome, "colima-"+profileControl)

// registryRestartArgv restarts the sandbox VM's registry container, which reads
// the port at startup. It is a package-level list, as the DNS repair's restarts
// are, because the caller's Runner runs it: this package starts no process
// itself (gt-6imyon).
var registryRestartArgv = []string{"docker", "--context", "colima-" + profileSandbox, "restart", "gt-registry"}

// registryWaitReads and registryWaitPause bound the wait for a starting
// registry before the repair judges it: six pauses of ten seconds, at most a
// minute (gt-hdhtid).
const (
	registryWaitReads = 7
	registryWaitPause = 10 * time.Second
)

// waitRegistrySettled reads the registry port's owner until the registry
// answers behind the sandbox forward, or a gt-control forward owns the port,
// which waiting cannot fix. It returns the last read at the bound, and a
// failed read ends the wait with that error (gt-hdhtid).
func waitRegistrySettled(ctx context.Context, run Runner, sleep func(time.Duration)) (Owner, error) {
	for read := 1; ; read++ {
		owner, err := RegistryOwner(ctx, run)
		if err != nil {
			return Owner{}, err
		}
		if owner.Profile == profileControl || (owner.Profile == profileSandbox && owner.Healthy) {
			return owner, nil
		}
		if read == registryWaitReads {
			return owner, nil
		}
		sleep(registryWaitPause)
	}
}

// RepairRegistry reads who owns the Mac's registry port, then cancels the
// gt-control VM's ssh forward of the port, when one holds it, and restarts
// gt-registry, returning the commands that ran, running nothing when the gt-sbx
// forward owns the port and the registry answers there (gt-77zpql).
func RepairRegistry(ctx context.Context, run Runner, home string) ([]Step, error) {
	if run == nil {
		return nil, errors.New("RepairRegistry: nil runner")
	}
	if home == "" {
		return nil, errors.New("RepairRegistry: empty home directory")
	}
	owner, err := RegistryOwner(ctx, run)
	if err != nil {
		return nil, fmt.Errorf("repair the registry forward: %w", err)
	}
	return repairRegistryOwner(ctx, run, home, owner)
}

// repairRegistryOwner repairs the registry forward from an owner the caller has
// already read, so a caller that waited on the owner does not read it again
// (gt-hdhtid).
func repairRegistryOwner(ctx context.Context, run Runner, home string, owner Owner) ([]Step, error) {
	if owner.Profile == profileSandbox && owner.Healthy {
		return nil, nil
	}
	var repair [][]string
	// An unhealthy gt-sbx forward holds the port itself, so no gt-control
	// forward is there to cancel and no port is read: the restart alone is the
	// repair, and a limactl list with no port must not stop it (gt-77zpql).
	if owner.Profile != profileSandbox {
		listArgv := []string{"env", "LIMA_HOME=" + filepath.Join(home, limaHome), "limactl", "list", "--json"}
		out, err := run(ctx, listArgv[0], listArgv[1:]...)
		if err != nil {
			// The runner's error may carry the command's output, so the step
			// names the failure without quoting it.
			return nil, fmt.Errorf("read the %s ssh port from limactl list: limactl list failed", profileControl)
		}
		port, err := controlSSHPort(out)
		if err != nil {
			return nil, fmt.Errorf("read the %s ssh port from limactl list: %w", profileControl, err)
		}
		// -O cancel drops the forward the gt-control ssh master opened on the
		// Mac's registry port; the gt-sbx forward cannot bind it while held
		// (gt-6imyon).
		repair = append(repair, []string{"ssh", "-S", filepath.Join(home, controlLimaDir, "ssh.sock"), "-O", "cancel",
			"-L", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", registryPort, registryPort),
			"-p", port, "127.0.0.1"})
	}
	repair = append(repair, registryRestartArgv)
	var steps []Step
	for _, argv := range repair {
		if _, err := run(ctx, argv[0], argv[1:]...); err != nil {
			return steps, fmt.Errorf("repair the registry forward: %s failed: %w", strings.Join(argv, " "), err)
		}
		steps = append(steps, Step{Command: strings.Join(argv, " ")})
	}
	return steps, nil
}

// controlSSHPort returns the ssh port limactl lists for the gt-control
// instance. The list is one JSON object per line, so every line is read and a
// line that is not an object is an error even after the instance's: only the
// named instance's port is returned, so another instance's port never reaches
// the cancel's argv. A second gt-control line, a missing port and a port outside
// 1..65535 — including one too long for an int — are each refused, and no
// message carries the command's output.
func controlSSHPort(list []byte) (string, error) {
	port := ""
	for _, line := range strings.Split(string(list), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var instance struct {
			Name         string      `json:"name"`
			SSHLocalPort json.Number `json:"sshLocalPort"`
		}
		if err := json.Unmarshal([]byte(line), &instance); err != nil {
			return "", errors.New("a line is not a JSON instance")
		}
		if instance.Name != "colima-"+profileControl {
			continue
		}
		if port != "" {
			return "", fmt.Errorf("limactl lists more than one %s instance", instance.Name)
		}
		raw := instance.SSHLocalPort.String()
		p, err := strconv.Atoi(raw)
		switch {
		case raw == "":
			return "", fmt.Errorf("the %s instance lists no ssh port", instance.Name)
		case err != nil || p < 1 || p > 65535:
			return "", fmt.Errorf("the %s instance's ssh port is outside 1..65535", instance.Name)
		}
		port = strconv.Itoa(p)
	}
	if port == "" {
		return "", fmt.Errorf("limactl lists no colima-%s instance", profileControl)
	}
	return port, nil
}
