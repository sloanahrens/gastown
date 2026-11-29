package squashrehearsal

import (
	"context"
	"slices"
	"testing"
)

// TestSquashRehearseBDCommand: bdCommand hands bd exactly the path, arguments,
// directory and environment it is given, and a nil environment becomes empty
// and non-nil so nothing is inherited. It builds the command and starts no
// process.
func TestSquashRehearseBDCommand(t *testing.T) {
	t.Parallel()
	env := []string{"HOME=/scratch/ws", "BEADS_DOLT_SERVER_PORT=4406"}
	cases := []struct {
		name    string
		path    string
		env     []string
		dir     string
		args    []string
		wantEnv []string
	}{
		{name: "given environment", path: "/opt/gt/bin/bd", env: env, dir: "/scratch/ws", args: []string{"--sandbox", "show", "--json"}, wantEnv: env},
		{name: "nil environment becomes empty", path: "/opt/gt/bin/bd", dir: "/scratch/ws", args: []string{"show"}, wantEnv: []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := bdCommand(context.Background(), tc.path, tc.env, tc.dir, tc.args)
			wantArgs := append([]string{tc.path}, tc.args...)
			if cmd.Path != tc.path || cmd.Dir != tc.dir || !slices.Equal(cmd.Args, wantArgs) {
				t.Fatalf("bdCommand path %q, dir %q, args %v; want %q, %q, %v", cmd.Path, cmd.Dir, cmd.Args, tc.path, tc.dir, wantArgs)
			}
			if cmd.Env == nil || !slices.Equal(cmd.Env, tc.wantEnv) {
				t.Fatalf("bdCommand env has %d entries (nil %t), want %d", len(cmd.Env), cmd.Env == nil, len(tc.wantEnv))
			}
		})
	}
}
