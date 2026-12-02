package tiersweep

import (
	"bytes"
	"fmt"
	"io"
	"reflect"
	"testing"
	"time"
)

// TestReadDockerEventsArgv: the command is the engine's events read with Unix-second
// bounds and the json format, run from "." with the inherited environment.
func TestReadDockerEventsArgv(t *testing.T) {
	t.Parallel()
	var dir string
	var argv []string
	var inherits bool
	exec := func(d string, inherited, a []string, out io.Writer) int {
		dir, argv, inherits = d, a, inherited == nil
		fmt.Fprint(out, "event\n")
		return 0
	}
	var buf bytes.Buffer
	readDockerEvents(exec, &buf, time.Unix(1700000000, 500000000), time.Unix(1700000060, 900000000))
	want := []string{"docker", "events", "--since", "1700000000", "--until", "1700000060", "--format", "{{json .}}"}
	if !reflect.DeepEqual(argv, want) {
		t.Errorf("argv = %q, want %q", argv, want)
	}
	if dir != "." || !inherits {
		t.Errorf("dir = %q, inherits = %t, want \".\" and true", dir, inherits)
	}
	if buf.String() != "event\n" {
		t.Errorf("output = %q, want %q", buf.String(), "event\n")
	}
}

// TestReadDockerEventsReturnsTheExitCode: a non-zero exit comes back unchanged,
// and w holds only the text the command wrote.
func TestReadDockerEventsReturnsTheExitCode(t *testing.T) {
	t.Parallel()
	exec := func(_ string, _ []string, _ []string, out io.Writer) int {
		fmt.Fprint(out, "Cannot connect to the Docker daemon\n")
		return 125
	}
	var buf bytes.Buffer
	got := readDockerEvents(exec, &buf, time.Unix(0, 0), time.Unix(60, 0))
	if got != 125 {
		t.Errorf("readDockerEvents() = %d, want 125", got)
	}
	if buf.String() != "Cannot connect to the Docker daemon\n" {
		t.Errorf("output = %q, want the command's text alone", buf.String())
	}
}
