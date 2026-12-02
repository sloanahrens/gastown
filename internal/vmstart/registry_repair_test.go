package vmstart

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// repairHome is the home directory the registry repair tests build the
// gt-control Lima paths from; RepairRegistry receives it and hands it to the
// Runner, so no file on disk is read.
const repairHome = "/Users/me"

const repairSockPath = repairHome + "/.colima/_lima/colima-gt-control/ssh.sock"

var (
	repairListArgv    = []string{"env", "LIMA_HOME=" + repairHome + "/.colima/_lima", "limactl", "list", "--json"}
	repairRestartArgv = []string{"docker", "--context", "colima-gt-sbx", "restart", "gt-registry"}
)

func repairCancelArgv(port string) []string {
	return []string{"ssh", "-S", repairSockPath, "-O", "cancel",
		"-L", "127.0.0.1:5001:127.0.0.1:5001", "-p", port, "127.0.0.1"}
}

func repairPSArgv(pid string) []string { return []string{"ps", "-o", "command=", "-p", pid} }

// The command lines ps prints for the listener each VM's forward leaves behind.
const (
	listenerSandbox = "ssh -S /Users/me/.colima/_lima/colima-gt-sbx/ssh.sock -L 127.0.0.1:5001:127.0.0.1:5001"
	listenerControl = "socat -d TCP-LISTEN:5001,fork,reuseaddr /Users/me/.colima/_lima/colima-gt-control/ssh.sock"
)

// registryOwnerReplies answers RegistryOwner's three reads: the named listener
// owns the port and the registry answers with the named code.
func registryOwnerReplies(listener, health string) map[string]reply {
	return map[string]reply{
		cmdKey(registryLsofArgv):     {out: "p4242\n"},
		cmdKey(repairPSArgv("4242")): {out: listener},
		cmdKey(registryCurlArgv):     {out: health},
	}
}

// limaInstance is one limactl list --json line for the named gt profile at the
// given sshLocalPort text.
func limaInstance(profile, port string) string {
	return `{"name":"colima-` + profile + `","status":"Running","sshLocalPort":` + port + "}\n"
}

// repairLimaList is limactl list --json output: the sandbox instance comes
// first with another port, so a parse that takes the first port the list
// mentions, rather than the gt-control instance's, fails the order test.
var repairLimaList = limaInstance("gt-sbx", "60099") + limaInstance("gt-control", "60022")

// TestVMStartRegistryRepairNoop: a healthy gt-sbx forward already owns the
// port, so the repair runs nothing after the owner read.
func TestVMStartRegistryRepairNoop(t *testing.T) {
	t.Parallel()
	r := &replyRunner{table: registryOwnerReplies(listenerSandbox, "200")}
	steps, err := RepairRegistry(context.Background(), r.run, repairHome)
	if err != nil {
		t.Fatalf("RepairRegistry: %v", err)
	}
	if len(steps) != 0 {
		t.Fatalf("steps = %v, want none", steps)
	}
	want := [][]string{registryLsofArgv, repairPSArgv("4242"), registryCurlArgv}
	if !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls = %q, want only the owner read %q", r.calls, want)
	}
}

// TestVMStartRegistryRepairOrder: a gt-control owner is canceled on the ssh
// port limactl lists for the control instance — not the other instance's — and
// gt-registry restarts after it, in that order.
func TestVMStartRegistryRepairOrder(t *testing.T) {
	t.Parallel()
	cancel := repairCancelArgv("60022")
	table := registryOwnerReplies(listenerControl, "200")
	table[cmdKey(repairListArgv)] = reply{out: repairLimaList}
	table[cmdKey(cancel)] = reply{}
	table[cmdKey(repairRestartArgv)] = reply{}
	r := &replyRunner{table: table}
	steps, err := RepairRegistry(context.Background(), r.run, repairHome)
	if err != nil {
		t.Fatalf("RepairRegistry: %v", err)
	}
	wantSteps := []Step{{Command: cmdKey(cancel)}, {Command: cmdKey(repairRestartArgv)}}
	if !reflect.DeepEqual(steps, wantSteps) {
		t.Fatalf("steps = %v, want %v", steps, wantSteps)
	}
	want := [][]string{registryLsofArgv, repairPSArgv("4242"), registryCurlArgv,
		repairListArgv, cancel, repairRestartArgv}
	if !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls = %q, want %q", r.calls, want)
	}
}

// TestVMStartRegistryRepairUnhealthySandbox: a gt-sbx forward that holds the
// port while the registry does not answer is repaired by the restart alone —
// no gt-control forward is there to cancel and no port is read — so the
// restart runs and limactl is never listed (gt-77zpql).
func TestVMStartRegistryRepairUnhealthySandbox(t *testing.T) {
	t.Parallel()
	table := registryOwnerReplies(listenerSandbox, "503")
	table[cmdKey(repairRestartArgv)] = reply{}
	r := &replyRunner{table: table}
	steps, err := RepairRegistry(context.Background(), r.run, repairHome)
	if err != nil {
		t.Fatalf("RepairRegistry: %v", err)
	}
	wantSteps := []Step{{Command: cmdKey(repairRestartArgv)}}
	if !reflect.DeepEqual(steps, wantSteps) {
		t.Fatalf("steps = %v, want %v", steps, wantSteps)
	}
	want := [][]string{registryLsofArgv, repairPSArgv("4242"), registryCurlArgv, repairRestartArgv}
	if !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls = %q, want %q", r.calls, want)
	}
}

// TestVMStartRegistryRepairPort: the cancel carries the listed port only when
// it is a TCP port; the smallest and largest are accepted. A failed list, a
// line that is not JSON — before or after the instance — no gt-control instance,
// two of them, a missing port and a port outside 1..65535, including one too
// long for an int, are each an error naming the step with no cancel or restart
// run, and the message carries none of the command's output.
func TestVMStartRegistryRepairPort(t *testing.T) {
	t.Parallel()
	const secret = "SECRET-OUTPUT"
	owner := [][]string{registryLsofArgv, repairPSArgv("4242"), registryCurlArgv}
	cases := []struct {
		name  string
		out   string
		fail  bool
		port  string // the port the cancel carries; "" for a refusal
		want  string // the refusal names this, beyond the step
		leaks bool   // out holds the secret a refusal must not echo
	}{
		{name: "the smallest port", out: limaInstance("gt-control", "1"), port: "1"},
		{name: "the largest port", out: limaInstance("gt-control", "65535"), port: "65535"},
		{name: "zero", out: limaInstance("gt-control", "0"), want: "outside 1..65535"},
		{name: "one past the largest port", out: limaInstance("gt-control", "65536"), want: "outside 1..65535"},
		{name: "a port too long for an int", out: limaInstance("gt-control", "999999999999999999999999"), want: "outside 1..65535"},
		{name: "a null ssh port", out: limaInstance("gt-control", "null"), want: "lists no ssh port"},
		{name: "a line that is not JSON", out: "not a JSON instance " + secret + "\n", want: "not a JSON instance", leaks: true},
		{name: "a line that is not JSON after the instance", out: limaInstance("gt-control", "60022") + "not a JSON instance " + secret + "\n", want: "not a JSON instance", leaks: true},
		{name: "two gt-control instances", out: limaInstance("gt-control", "60022") + limaInstance("gt-control", "60022"), want: "more than one"},
		{name: "no gt-control instance", out: limaInstance("gt-sbx", "60099"), want: "lists no colima-gt-control instance"},
		{name: "the list fails", out: repairLimaList + secret, fail: true, want: "limactl list failed", leaks: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			table := registryOwnerReplies(listenerControl, "200")
			entry := reply{out: tc.out}
			if tc.fail {
				entry.err = errors.New("the command failed")
			}
			table[cmdKey(repairListArgv)] = entry
			var cancel []string
			if tc.port != "" {
				cancel = repairCancelArgv(tc.port)
				table[cmdKey(cancel)] = reply{}
				table[cmdKey(repairRestartArgv)] = reply{}
			}
			r := &replyRunner{table: table}
			steps, err := RepairRegistry(context.Background(), r.run, repairHome)
			if tc.port == "" {
				if err == nil {
					t.Fatal("RepairRegistry reported success on a list it could not read")
				}
				if !strings.Contains(err.Error(), "limactl list") {
					t.Fatalf("error = %q, want it to name the limactl list step", err)
				}
				if !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error = %q, want it to hold %q", err, tc.want)
				}
				if tc.leaks && strings.Contains(err.Error(), secret) {
					t.Fatalf("error = %q, want none of the command's output", err)
				}
				if steps != nil {
					t.Fatalf("steps = %v, want none", steps)
				}
				want := append(append([][]string{}, owner...), repairListArgv)
				if !reflect.DeepEqual(r.calls, want) {
					t.Fatalf("calls = %q, want %q and no repair", r.calls, want)
				}
				return
			}
			if err != nil {
				t.Fatalf("RepairRegistry: %v", err)
			}
			wantSteps := []Step{{Command: cmdKey(cancel)}, {Command: cmdKey(repairRestartArgv)}}
			if !reflect.DeepEqual(steps, wantSteps) {
				t.Fatalf("steps = %v, want %v", steps, wantSteps)
			}
			want := [][]string{registryLsofArgv, repairPSArgv("4242"), registryCurlArgv,
				repairListArgv, cancel, repairRestartArgv}
			if !reflect.DeepEqual(r.calls, want) {
				t.Fatalf("calls = %q, want %q", r.calls, want)
			}
		})
	}
}

// TestVMStartRegistryRepairStops: a failed read or repair command ends the
// repair, so the steps report only what ran and the commands after the failure
// never run.
func TestVMStartRegistryRepairStops(t *testing.T) {
	t.Parallel()
	cancel := repairCancelArgv("60022")
	owner := [][]string{registryLsofArgv, repairPSArgv("4242"), registryCurlArgv}
	before := append(append([][]string{}, owner...), repairListArgv)
	cases := []struct {
		name      string
		fail      []string
		failOut   string
		wantCalls [][]string
		wantSteps []Step
	}{
		{name: "the owner read fails", fail: registryLsofArgv, wantCalls: owner[:1]},
		// The failed list still prints a usable port, so a repair that ignores
		// the error would cancel a port and pass a check that only wanted none.
		{name: "the list fails", fail: repairListArgv, failOut: repairLimaList, wantCalls: before},
		{name: "the cancel fails", fail: cancel,
			wantCalls: append(append([][]string{}, before...), cancel)},
		{name: "the restart fails", fail: repairRestartArgv,
			wantCalls: append(append([][]string{}, before...), cancel, repairRestartArgv),
			wantSteps: []Step{{Command: cmdKey(cancel)}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			table := registryOwnerReplies(listenerControl, "200")
			table[cmdKey(repairListArgv)] = reply{out: repairLimaList}
			table[cmdKey(cancel)] = reply{}
			table[cmdKey(repairRestartArgv)] = reply{}
			table[cmdKey(tc.fail)] = reply{out: tc.failOut, err: errors.New("the command failed")}
			r := &replyRunner{table: table}
			steps, err := RepairRegistry(context.Background(), r.run, repairHome)
			if err == nil {
				t.Fatal("RepairRegistry reported success after a failed command")
			}
			if !reflect.DeepEqual(steps, tc.wantSteps) {
				t.Fatalf("steps = %v, want %v", steps, tc.wantSteps)
			}
			if !reflect.DeepEqual(r.calls, tc.wantCalls) {
				t.Fatalf("calls = %q, want %q", r.calls, tc.wantCalls)
			}
		})
	}
}

// TestVMStartRegistryRepairRefuses: a nil runner and an empty home are refused
// before any command runs.
func TestVMStartRegistryRepairRefuses(t *testing.T) {
	t.Parallel()
	t.Run("a nil runner", func(t *testing.T) {
		t.Parallel()
		steps, err := RepairRegistry(context.Background(), nil, repairHome)
		if err == nil {
			t.Fatal("RepairRegistry accepted a nil runner")
		}
		if steps != nil {
			t.Fatalf("steps = %v, want none", steps)
		}
	})
	t.Run("an empty home", func(t *testing.T) {
		t.Parallel()
		var calls [][]string
		record := func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, append([]string{name}, args...))
			return nil, nil
		}
		steps, err := RepairRegistry(context.Background(), record, "")
		if err == nil {
			t.Fatal("RepairRegistry accepted an empty home")
		}
		if steps != nil {
			t.Fatalf("steps = %v, want none", steps)
		}
		if len(calls) != 0 {
			t.Fatalf("calls = %q, want none", calls)
		}
	})
}
