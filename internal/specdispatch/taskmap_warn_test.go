package specdispatch

import (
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

func TestTaskmapWarnQuiet(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, goal, constraints string }{
		{"existing with flags and arguments", "Run `gt done`, `gt done --status DONE`, `gt backlog digest --json`.", "Edit internal/cmd/x.go."},
		{"argument after leaf command", "Run `gt done now`.", "Edit internal/cmd/x.go."},
		{"existing deep command with flags", "Run `gt town cluster access --plan p.json`.", "Edit internal/cmd/x.go."},
		{"names task map", "Run `gt frobnicate`.", "Edit internal/cmd/x.go and internal/taskmap/place_x.go."},
		{"edits no cmd file", "Run `gt frobnicate`.", "Edit internal/specdispatch/x.go."},
		{"no command word", "Run `gt --help`.", "Edit internal/cmd/x.go."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if v := Lint(taskmapSpec(tc.goal, tc.constraints), defaultTemplate()); len(v.Warnings) != 0 {
				t.Errorf("warnings = %q, want none", v.Warnings)
			}
		})
	}
}
