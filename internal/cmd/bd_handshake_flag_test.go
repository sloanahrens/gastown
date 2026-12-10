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

// skipFlagCmd builds the command at path ("gt daemon run") with no flags.
func skipFlagCmd(t *testing.T, path string) *cobra.Command {
	t.Helper()
	names := strings.Fields(path)
	cmd := &cobra.Command{Use: names[0]}
	for _, name := range names[1:] {
		child := &cobra.Command{Use: name}
		cmd.AddCommand(child)
		cmd = child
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
	cmd := skipFlagCmd(t, "gt daemon run")
	cmd.Flags().Bool(skipBDHandshakeFlag, true, "skip the handshake")
	if err := gateTownCommand(cmd, gate); err != nil {
		t.Fatalf("gateTownCommand(gt daemon run --skip-bd-handshake) = %v, want nil", err)
	}
	if *calls != 0 || !gate.skipHandshake || out.String() != skipBDHandshakeLine+"\n" {
		t.Errorf("handshake calls = %d, skip field = %v, output = %q; want 0 calls, field true, the skip line", *calls, gate.skipHandshake, out.String())
	}
}

func TestSkipFlagUnsetHandshakes(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name     string
		register func(*cobra.Command)
		// preset is the skip an earlier command left set; a command that
		// carries the flag unset must clear it and run the handshake.
		preset bool
	}{
		{name: "absent", register: func(*cobra.Command) {}},
		{name: "false", preset: true, register: func(c *cobra.Command) {
			c.Flags().Bool(skipBDHandshakeFlag, false, "skip the handshake")
		}},
		{name: "not a bool", preset: true, register: func(c *cobra.Command) {
			c.Flags().String(skipBDHandshakeFlag, "true", "skip the handshake")
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			gate, calls, out := skipFlagGate()
			gate.setSkipHandshake(row.preset)
			cmd := skipFlagCmd(t, "gt daemon run")
			row.register(cmd)
			if err := gateTownCommand(cmd, gate); !errors.Is(err, skipFlagRefusal) {
				t.Fatalf("gateTownCommand(gt daemon run, %s flag) = %v, want the handshake refusal", row.name, err)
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
	if err := gateTownCommand(skipFlagCmd(t, "gt sling"), gate); !errors.Is(err, skipFlagRefusal) {
		t.Fatalf("gateTownCommand(gt sling) = %v, want the handshake refusal", err)
	}
	if *calls != 1 || gate.skipHandshake || out.Len() != 0 {
		t.Errorf("handshake calls = %d, skip field = %v, output = %q; want 1 call, field false, nothing", *calls, gate.skipHandshake, out.String())
	}
}

func TestSkipFlagRealDaemonRun(t *testing.T) {
	t.Parallel()
	f := daemonRunCmd.Flags().Lookup(skipBDHandshakeFlag)
	if f == nil {
		t.Fatalf("gt daemon run does not register --%s", skipBDHandshakeFlag)
	}
	if err := f.Value.Set("true"); err != nil {
		t.Fatalf("set --%s on gt daemon run: %v", skipBDHandshakeFlag, err)
	}
	t.Cleanup(func() {
		if err := f.Value.Set("false"); err != nil {
			t.Errorf("reset --%s on gt daemon run: %v", skipBDHandshakeFlag, err)
		}
	})
	gate, calls, out := skipFlagGate()
	if err := gateTownCommand(daemonRunCmd, gate); err != nil {
		t.Fatalf("gateTownCommand(the real gt daemon run, --%s) = %v, want nil", skipBDHandshakeFlag, err)
	}
	if *calls != 0 || !gate.skipHandshake || out.String() != skipBDHandshakeLine+"\n" {
		t.Errorf("handshake calls = %d, skip field = %v, output = %q; want 0 calls, field true, the skip line", *calls, gate.skipHandshake, out.String())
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
