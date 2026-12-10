package cmd

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

var skipFlagRefusal = errors.New("bd handshake refused")

func skipFlagGatedCmd(t *testing.T, path string, withFlag, set bool) *cobra.Command {
	t.Helper()
	names := strings.Fields(path)
	cmd := &cobra.Command{Use: names[0]}
	for _, name := range names[1:] {
		child := &cobra.Command{Use: name}
		cmd.AddCommand(child)
		cmd = child
	}
	if withFlag {
		cmd.Flags().Bool(skipBDHandshakeFlag, set, "skip the handshake")
	}
	return cmd
}

// skipFlagGate returns a gate that counts handshake calls and refuses.
func skipFlagGate() (*townStartGate, *int, *bytes.Buffer) {
	calls, out := new(int), new(bytes.Buffer)
	return &townStartGate{
		townRoot:  func() string { return "/town" },
		config:    func(string) error { return nil },
		handshake: func(context.Context, string) error { *calls++; return skipFlagRefusal },
		out:       out,
	}, calls, out
}

func TestSkipFlagGatesDaemonRun(t *testing.T) {
	t.Parallel()
	gate, calls, out := skipFlagGate()
	if err := gateTownCommand(skipFlagGatedCmd(t, "gt daemon run", true, true), gate); err != nil {
		t.Fatalf("gateTownCommand(gt daemon run --skip-bd-handshake) = %v, want nil", err)
	}
	if *calls != 0 || !gate.skipHandshake || out.String() != skipBDHandshakeLine+"\n" {
		t.Errorf("handshake calls = %d, skip field = %v, output = %q; want 0 calls, field true, the skip line", *calls, gate.skipHandshake, out.String())
	}
}

func TestSkipFlagUnsetHandshakes(t *testing.T) {
	for name, flags := range map[string][2]bool{"absent": {false, false}, "false": {true, false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gate, calls, out := skipFlagGate()
			if err := gateTownCommand(skipFlagGatedCmd(t, "gt daemon run", flags[0], flags[1]), gate); !errors.Is(err, skipFlagRefusal) {
				t.Fatalf("gateTownCommand(gt daemon run, %s flag) = %v, want the handshake refusal", name, err)
			}
			if *calls != 1 || gate.skipHandshake || out.Len() != 0 {
				t.Errorf("handshake calls = %d, skip field = %v, output = %q; want 1 call, field false, nothing", *calls, gate.skipHandshake, out.String())
			}
		})
	}
}

func TestSkipFlagOnlyOnDaemonRun(t *testing.T) {
	t.Parallel()
	gate, calls, out := skipFlagGate()
	if err := gateTownCommand(skipFlagGatedCmd(t, "gt sling", false, false), gate); !errors.Is(err, skipFlagRefusal) {
		t.Fatalf("gateTownCommand(gt sling) = %v, want the handshake refusal", err)
	}
	if *calls != 1 || gate.skipHandshake || out.Len() != 0 {
		t.Errorf("handshake calls = %d, skip field = %v, output = %q; want 1 call, field false, nothing", *calls, gate.skipHandshake, out.String())
	}
}

func TestDaemonRunRegistersTheSkipFlag(t *testing.T) {
	t.Parallel()
	f := daemonRunCmd.Flags().Lookup(skipBDHandshakeFlag)
	if f == nil {
		t.Fatalf("gt daemon run does not register --%s", skipBDHandshakeFlag)
	}
	if !f.Hidden || f.DefValue != "false" || f.Value.Type() != "bool" {
		t.Errorf("--%s: hidden = %v, default = %q, type = %q; want true, false, bool", skipBDHandshakeFlag, f.Hidden, f.DefValue, f.Value.Type())
	}
	for path := range bdHandshakeGatedCommands {
		if path != "gt daemon run" && findCommand(t, path).Flags().Lookup(skipBDHandshakeFlag) != nil {
			t.Errorf("%q registers --%s; only gt daemon run may", path, skipBDHandshakeFlag)
		}
	}
}
