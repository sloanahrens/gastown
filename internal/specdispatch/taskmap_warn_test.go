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

// Rows with a want name exactly that command, so a dead regex fails them; rows with
// an empty want must hold no warning. Each quiet row also names `gt frobnicate`.
func TestTaskmapWarnRows(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, goal, constraints, want string }{
		{"deep new command", "Run `gt town cluster frobnicate`.", "Edit internal/cmd/x.go.", "gt town cluster frobnicate"},
		{"directory without file path", "Run `gt frobnicate`.", "Edit code in internal/cmd.", "gt frobnicate"},
		{"existing with flags and arguments", "Run `gt done`, `gt done --status DONE`, `gt backlog digest --json`, `gt frobnicate`.", "Edit internal/cmd/x.go.", "gt frobnicate"},
		{"argument after leaf command", "Run `gt done now`, `gt frobnicate`.", "Edit internal/cmd/x.go.", "gt frobnicate"},
		{"existing deep command with flags", "Run `gt town cluster access --plan p.json`, `gt frobnicate`.", "Edit internal/cmd/x.go.", "gt frobnicate"},
		{"no command word", "Run `gt --help`, `gt frobnicate`.", "Edit internal/cmd/x.go.", "gt frobnicate"},
		{"names task map", "Run `gt frobnicate`.", "Edit internal/cmd/x.go and internal/taskmap/place_x.go.", ""},
		{"edits no cmd file", "Run `gt frobnicate`.", "Edit internal/specdispatch/x.go.", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := Lint(taskmapSpec(tc.goal, tc.constraints), defaultTemplate())
			if tc.want == "" {
				if len(v.Warnings) != 0 {
					t.Errorf("warnings = %q, want none", v.Warnings)
				}
				return
			}
			if exact := fmt.Sprintf(taskmapWarnText, tc.want); len(v.Warnings) != 1 || v.Warnings[0] != exact {
				t.Errorf("warnings = %q, want exactly %q", v.Warnings, exact)
			}
		})
	}
}
