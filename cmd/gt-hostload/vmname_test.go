package main

import (
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeLsof answers lsof with text and err and records the call it saw.
type fakeLsof struct {
	text, name string
	err        error
	timeout    time.Duration
	args       []string
}

func (f *fakeLsof) read(timeout time.Duration, name string, args ...string) (string, error) {
	f.timeout, f.name, f.args = timeout, name, args
	return f.text, f.err
}

// fakeExit stands in for the *exec.ExitError the seam returns, so a test needs
// no process: it names a process exit code the way exec.ExitError does
// (gt-azuxeo).
type fakeExit int

func (e fakeExit) Error() string { return "exit status " + strconv.Itoa(int(e)) }
func (e fakeExit) ExitCode() int { return int(e) }

// TestLsofVM names the VM an lsof read shows. An exit 1 with no output is a
// process it cannot read (another user's VM), the same case as an unnamed VM;
// every other failure is an error naming the pid (gt-azuxeo).
func TestLsofVM(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		text    string
		err     error
		want    string
		wantErr bool
	}{
		{"normal read names the VM", "/Users/me/.colima/_lima/colima-gt-sbx/disk", nil, "sbx", false},
		{"normal read with no VM", "/usr/lib/dyld", nil, "", false},
		{"exit 1 with no output is unnamed", "", fakeExit(1), "", false},
		{"exit 2 still fails", "", fakeExit(2), "", true},
		{"signal kill still fails", "", fakeExit(-1), "", true},
		{"exit 1 with output still fails", "/Users/me/.colima/_lima/colima-gt-sbx/disk", fakeExit(1), "", true},
		{"a plain error still fails", "", errors.New("exit status 1"), "", true},
	} {
		got, err := lsofVM(4242, (&fakeLsof{text: c.text, err: c.err}).read)
		if c.wantErr {
			if got != "" || err == nil || !strings.Contains(err.Error(), "4242") {
				t.Errorf("%s: lsofVM(%q, %v) = %q, %v; want empty name and an error naming pid 4242", c.name, c.text, c.err, got, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: lsofVM(%q, %v) = %q, %v; want %q, nil", c.name, c.text, c.err, got, err, c.want)
		}
	}
}

// TestLsofVMRecordsCall: lsof runs as lsof -p pid under a 10 s timeout.
func TestLsofVMRecordsCall(t *testing.T) {
	t.Parallel()
	f := &fakeLsof{}
	if _, err := lsofVM(4242, f.read); err != nil {
		t.Fatalf("lsofVM: %v", err)
	}
	if f.timeout != 10*time.Second || f.name != "lsof" || !reflect.DeepEqual(f.args, []string{"-p", "4242"}) {
		t.Errorf("read called with timeout %v, %q %q; want 10s, lsof -p 4242", f.timeout, f.name, f.args)
	}
}
