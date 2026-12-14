package specdispatch

import (
	"fmt"
	"strings"
	"testing"
)

// taskmapSpec is goodSpec with Goal and Constraints replaced and their paths on main.
func taskmapSpec(goal, constraints string) Spec {
	s := goodSpec()
	s.Description = strings.Replace(s.Description, "A thing exists.", goal, 1)
	s.Description = strings.Replace(s.Description, "Go only.", constraints, 1)
	s.Target = targetOf(constraintFilePaths(constraints)...)
	return s
}

// The tests call Lint, the call site: removing the lint.go wiring reddens them.
func TestTaskmapWarnNamesNewCommands(t *testing.T) {
	t.Parallel()
	s := taskmapSpec("Run `gt frobnicate`; not `gt frobnicate` again.", "Edit internal/cmd/frob.go and run `gt spec frobnicate`.")
	plain := taskmapSpec("Run `gt done`.", "Edit internal/cmd/frob.go.")
	v, base := Lint(s, defaultTemplate()), Lint(plain, defaultTemplate())
	const want = "no task-map entry for gt frobnicate, gt spec frobnicate"
	if len(v.Warnings) != 1 || !strings.Contains(v.Warnings[0], want) || v.Route != base.Route || base.Route != RouteDispatch || len(base.Warnings) != 0 {
		t.Fatalf("warnings = %q / %q, Route = %s / %s; want one naming %q on dispatch", v.Warnings, base.Warnings, v.Route, base.Route, want)
	}
}

func TestTaskmapWarnFollowsDepthAndDirectory(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, goal, constraints, want string }{
		{"deep new command", "Run `gt town cluster frobnicate`.", "Edit internal/cmd/x.go.", "gt town cluster frobnicate"},
		{"directory without file path", "Run `gt frobnicate`.", "Edit code in internal/cmd.", "gt frobnicate"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := Lint(taskmapSpec(tc.goal, tc.constraints), defaultTemplate())
			want := "no task-map entry for " + tc.want + ";"
			if len(v.Warnings) != 1 || !strings.Contains(v.Warnings[0], want) {
				t.Errorf("warnings = %q, want one holding %q", v.Warnings, want)
			}
		})
	}
}

// Each quiet row also names `gt frobnicate`, which must warn: the regex is live, so only the quiet span is silent.
func TestTaskmapWarnQuiet(t *testing.T) {
	t.Parallel()
	const want = "gt frobnicate"
	tests := []struct{ name, goal string }{
		{"existing with flags and arguments", "Run `gt done`, `gt done --status DONE`, `gt backlog digest --json`, `gt frobnicate`."},
		{"argument after leaf command", "Run `gt done now`, `gt frobnicate`."},
		{"existing deep command with flags", "Run `gt town cluster access --plan p.json`, `gt frobnicate`."},
		{"no command word", "Run `gt --help`, `gt frobnicate`."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := Lint(taskmapSpec(tc.goal, "Edit internal/cmd/x.go."), defaultTemplate())
			if exact := fmt.Sprintf(taskmapWarnText, want); len(v.Warnings) != 1 || v.Warnings[0] != exact {
				t.Errorf("warnings = %q, want exactly %q", v.Warnings, exact)
			}
		})
	}
}

// The switch rows are quiet only because of the switch: the same goal warns when the switch is on.
func TestTaskmapWarnSwitches(t *testing.T) {
	t.Parallel()
	const goal = "Run `gt frobnicate`."
	on := Lint(taskmapSpec(goal, "Edit internal/cmd/x.go."), defaultTemplate())
	if len(on.Warnings) != 1 {
		t.Fatalf("switch on: warnings = %q, want one", on.Warnings)
	}
	tests := []struct{ name, constraints string }{
		{"names task map", "Edit internal/cmd/x.go and internal/taskmap/place_x.go."},
		{"edits no cmd file", "Edit internal/specdispatch/x.go."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if v := Lint(taskmapSpec(goal, tc.constraints), defaultTemplate()); len(v.Warnings) != 0 {
				t.Errorf("warnings = %q, want none", v.Warnings)
			}
		})
	}
}
