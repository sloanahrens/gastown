package cmd

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// externalContainerTownRoot writes a town root whose mayor/town.json names the
// town's Dolt listener and the Docker container that runs it (gt-xeb1x), and
// returns it.
func externalContainerTownRoot(t *testing.T, container string) string {
	t.Helper()
	townRoot := t.TempDir()
	mayor := filepath.Join(townRoot, "mayor")
	if err := os.MkdirAll(mayor, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"town","version":2,"name":"t","dolt":{"port":3307,"external_container":"` + container + `"}}`
	if err := os.WriteFile(filepath.Join(mayor, "town.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return townRoot
}

// doltContainerCommands is the set of commands the container mode changes, each
// run the way its cobra command runs it.
var doltContainerCommands = []struct {
	name string
	run  func() error
}{
	{"start", func() error { return runDoltStart(nil, nil) }},
	{"stop", func() error { return runDoltStop(nil, nil) }},
	{"restart", func() error { return runDoltRestart(nil, nil) }},
	{"status", func() error { return runDoltStatus(nil, nil) }},
	{"kill-imposters", func() error { return runDoltKillImposters(nil, nil) }},
}

// TestDoltContainerCommandsRefuseAnUnusableContainerName: every command that
// resolves the town's Dolt reports a dolt.external_container that is not a
// Docker container name, instead of reading it as a town with no container and
// acting on a host process (gt-xeb1x).
//
//testpolicy:allow parallel — the dolt commands resolve the town root from process-wide cwd and GT_TOWN_ROOT
func TestDoltContainerCommandsRefuseAnUnusableContainerName(t *testing.T) {
	townRoot := externalContainerTownRoot(t, "-v")
	//testpolicy:allow no-chdir — the dolt commands resolve the town root by walking up from the process cwd
	t.Chdir(t.TempDir())
	//testpolicy:allow no-env — GT_TOWN_ROOT is the fallback the commands read when the cwd is outside a town
	t.Setenv("GT_TOWN_ROOT", townRoot)

	for _, tt := range doltContainerCommands {
		err := tt.run()
		if err == nil {
			t.Errorf("gt dolt %s accepted dolt.external_container = %q, want an error", tt.name, "-v")
			continue
		}
		if !strings.Contains(err.Error(), "dolt.external_container") {
			t.Errorf("gt dolt %s error %q does not name dolt.external_container", tt.name, err)
		}
	}
}

// TestDoltContainerCommandsSurfaceDockerFailures: start, stop and restart reach
// Dolt through docker, and a docker that cannot run is the command's error; the
// imposter sweep refuses a container town outright (gt-xeb1x).
//
//testpolicy:allow parallel — the dolt commands resolve the town root from process-wide cwd and GT_TOWN_ROOT
func TestDoltContainerCommandsSurfaceDockerFailures(t *testing.T) {
	townRoot := externalContainerTownRoot(t, "gt-dolt")
	//testpolicy:allow no-chdir — the dolt commands resolve the town root by walking up from the process cwd
	t.Chdir(t.TempDir())
	//testpolicy:allow no-env — GT_TOWN_ROOT is the fallback the commands read when the cwd is outside a town
	t.Setenv("GT_TOWN_ROOT", townRoot)
	//testpolicy:allow no-env — PATH is the lookup that makes docker unfindable, so the test runs no engine
	t.Setenv("PATH", t.TempDir())

	// refusal is the whole line doltserver.RefuseUnreachableDocker returns for verb.
	refusal := func(verb string) string {
		return "gt dolt " + verb + ": the server runs in container gt-dolt on the host and this gt has no docker socket; on the Mac run: docker " + verb + " gt-dolt"
	}
	tests := []struct {
		name string
		run  func() error
		want string
	}{
		{"start", func() error { return runDoltStart(nil, nil) }, refusal("start")},
		{"stop", func() error { return runDoltStop(nil, nil) }, refusal("stop")},
		{"restart", func() error { return runDoltRestart(nil, nil) }, refusal("restart")},
		{"kill-imposters", func() error { return runDoltKillImposters(nil, nil) }, `dolt.external_container = "gt-dolt": a container's port is held by its own docker forward, and gt never signals a process it did not start — nothing to kill`},
	}
	for _, tt := range tests {
		err := tt.run()
		if err == nil {
			t.Errorf("gt dolt %s with no docker succeeded, want an error", tt.name)
			continue
		}
		// Exact match: a wrapped error (a "restart failed: " prefix) is not the refusal line.
		if err.Error() != tt.want {
			t.Errorf("gt dolt %s error = %q, want %q", tt.name, err, tt.want)
		}
	}
}

// TestDoltContainerStatusReportsTheListenerNotThePid: `gt dolt status` in a
// town whose Dolt runs in a container reports the container's listener, not a
// host pid: with nothing answering the SQL ping it prints the container as
// unreachable even while a live process holds the pid file, names the
// connection it tried, and leaves the pid file alone (gt-zbj2y).
//
//testpolicy:allow parallel — the command resolves the town root from process-wide cwd and GT_TOWN_ROOT, and the report goes to the process stdout
func TestDoltContainerStatusReportsTheListenerNotThePid(t *testing.T) {
	townRoot := externalContainerTownRoot(t, "gt-dolt")
	// The listener is an address no dial can reach: "[" is not a bracketed
	// host, so the SQL ping fails in-process with no resolver, socket, server
	// or Docker, and the report has to say the container is unreachable.
	townConfig := `{"type":"town","version":2,"name":"t","dolt":{"host":"[","port":9,"external_container":"gt-dolt"}}`
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "town.json"), []byte(townConfig), 0o600); err != nil {
		t.Fatal(err)
	}

	// A pid file naming a live process: the host-process status would call the
	// server running. Container mode reads the listener instead, and must not
	// read or remove the file.
	pidFile := filepath.Join(townRoot, "daemon", "dolt.pid")
	if err := os.MkdirAll(filepath.Dir(pidFile), 0o755); err != nil {
		t.Fatal(err)
	}
	livePID := strconv.Itoa(os.Getpid())
	if err := os.WriteFile(pidFile, []byte(livePID), 0o644); err != nil {
		t.Fatal(err)
	}

	//testpolicy:allow no-chdir — the command resolves the town root by walking up from the process cwd
	t.Chdir(t.TempDir())
	//testpolicy:allow no-env — GT_TOWN_ROOT is the fallback the command reads when the cwd is outside a town
	t.Setenv("GT_TOWN_ROOT", townRoot)

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	stdout := os.Stdout
	//testpolicy:allow no-global-swap — the status report goes to the process stdout; the pipe reads it
	os.Stdout = w
	t.Cleanup(func() {
		//testpolicy:allow no-global-swap — restores the os.Stdout swapped above
		os.Stdout = stdout
		r.Close()
	})

	statusErr := runDoltStatus(nil, nil)
	w.Close()
	out, readErr := io.ReadAll(r)
	if readErr != nil {
		t.Fatalf("reading status output: %v", readErr)
	}
	if statusErr != nil {
		t.Fatalf("gt dolt status over a stopped container: %v", statusErr)
	}

	if want := "Dolt server is unreachable (container gt-dolt)"; !strings.Contains(string(out), want) {
		t.Errorf("status output does not report the unreachable container, want %q:\n%s", want, out)
	}
	if want := "Connection: root@tcp([:9)/"; !strings.Contains(string(out), want) {
		t.Errorf("status output does not name the connection it tried, want %q:\n%s", want, out)
	}
	if strings.Contains(string(out), "PID") {
		t.Errorf("status output reports a host pid in container mode:\n%s", out)
	}

	got, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("status read or removed the pid file: %v", err)
	}
	if string(got) != livePID {
		t.Errorf("pid file = %q, want it left untouched at %q", got, livePID)
	}
}

// TestDoltStatusUnreachableSaysSo: a failed SQL ping reads as unreachable, with
// the ping error and the 2 s bound beside it, not as a stopped container that
// sends the reader looking for a dead process (gt-1zklt8).
func TestDoltStatusUnreachableSaysSo(t *testing.T) {
	t.Parallel()
	townRoot := externalContainerTownRoot(t, "gt-dolt")
	reads := stubStatusReads(townRoot)
	reads.isRunning = func(string) (bool, int, error) {
		return false, 0, errors.New("dial tcp 127.0.0.1:3307: connect: connection refused")
	}
	out, err := runStatusIntoBuffer(t, reads)
	if err != nil {
		t.Fatalf("gt dolt status: %v", err)
	}
	for _, want := range []string{
		"Dolt server is unreachable (container gt-dolt)",
		"Ping: dial tcp 127.0.0.1:3307: connect: connection refused",
		"The container may still be running; a failed ping says only that no SQL answer came within 2 s",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status output does not carry %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "not running") {
		t.Errorf("status output calls a container whose ping failed \"not running\":\n%s", out)
	}
}

// TestDoltStatusStoppedContainer: the stopped branch keeps its own wording, so
// only a failed ping reads unreachable (gt-1zklt8).
func TestDoltStatusStoppedContainer(t *testing.T) {
	t.Parallel()
	townRoot := externalContainerTownRoot(t, "gt-dolt")
	reads := stubStatusReads(townRoot)
	reads.isRunning = func(string) (bool, int, error) { return false, 0, nil }
	out, err := runStatusIntoBuffer(t, reads)
	if err != nil {
		t.Fatalf("gt dolt status: %v", err)
	}
	if want := "Dolt server is not running (container gt-dolt)"; !strings.Contains(out, want) {
		t.Errorf("status output does not carry %q:\n%s", want, out)
	}
}
