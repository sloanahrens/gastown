package forgejoresync

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
)

// TestRunExecGuardRefusals drives each branch of the guard over an in-memory tree,
// so a refusal is shown to be reported and a clean tree to pass, without reading the
// repository.
func TestRunExecGuardRefusals(t *testing.T) {
	t.Parallel()
	const (
		clean = "package run\n\nfunc other() int { return 1 }\n"
		// The constructor's name is the one the allowed map lists.
		runnerSrc = "package run\n\nimport \"os/exec\"\n\ntype runner struct{}\n\n" +
			"func (r runner) start() *exec.Cmd { return exec.CommandContext(nil, \"git\") }\n"
	)
	allowed := map[string]bool{"internal/run/run.go:runner.start": true}
	cases := []struct {
		name    string
		tree    fs.FS
		roots   []string
		allowed map[string]bool
		want    string
		wantNil bool
	}{
		{
			name: "an exec.Command in an unlisted function is reported",
			tree: fstest.MapFS{"internal/run/run.go": {Data: []byte(
				"package run\n\nimport \"os/exec\"\n\nfunc other() { _ = exec.Command(\"git\") }\n")}},
			want: "outside a scrubbed constructor (internal/run/run.go:other)",
		},
		{
			name: "an exec.CommandContext in an unlisted function is reported",
			tree: fstest.MapFS{"internal/run/run.go": {Data: []byte(
				"package run\n\nimport \"os/exec\"\n\nfunc other() { _ = exec.CommandContext(nil, \"git\") }\n")}},
			want: "outside a scrubbed constructor",
		},
		{
			name: "an exec call under an import alias is reported",
			tree: fstest.MapFS{"internal/run/run.go": {Data: []byte(
				"package run\n\nimport osexec \"os/exec\"\n\nfunc other() { _ = osexec.Command(\"git\") }\n")}},
			want: "outside a scrubbed constructor",
		},
		{
			name: "an exec call in a package-level variable is reported",
			tree: fstest.MapFS{"internal/run/run.go": {Data: []byte(
				"package run\n\nimport \"os/exec\"\n\nvar cmd = exec.Command(\"git\")\n")}},
			want: "outside a scrubbed constructor (internal/run/run.go)",
		},
		{
			name: "an exec.Command taken as a function value is reported",
			tree: fstest.MapFS{"internal/run/run.go": {Data: []byte(
				"package run\n\nimport \"os/exec\"\n\nfunc other() { run := exec.Command; _ = run }\n")}},
			want: "outside a scrubbed constructor (internal/run/run.go:other)",
		},
		{
			name: "an exec.Cmd literal is reported, since it starts a child with no Command call",
			tree: fstest.MapFS{"internal/run/run.go": {Data: []byte(
				"package run\n\nimport \"os/exec\"\n\nfunc other() { _ = &exec.Cmd{Path: \"/bin/git\"} }\n")}},
			want: "outside a scrubbed constructor (internal/run/run.go:other)",
		},
		{
			name: "new of exec.Cmd is reported",
			tree: fstest.MapFS{"internal/run/run.go": {Data: []byte(
				"package run\n\nimport \"os/exec\"\n\nfunc other() { _ = new(exec.Cmd) }\n")}},
			want: "outside a scrubbed constructor (internal/run/run.go:other)",
		},
		{
			name: "os.StartProcess is reported",
			tree: fstest.MapFS{"internal/run/run.go": {Data: []byte(
				"package run\n\nimport \"os\"\n\nfunc other() { _, _ = os.StartProcess(\"/bin/git\", nil, nil) }\n")}},
			want: "outside a scrubbed constructor (internal/run/run.go:other)",
		},
		{
			name: "a syscall.ForkExec under an import alias is reported",
			tree: fstest.MapFS{"internal/run/run.go": {Data: []byte(
				"package run\n\nimport sc \"syscall\"\n\nfunc other() { _, _ = sc.ForkExec(\"/bin/git\", nil, nil) }\n")}},
			want: "outside a scrubbed constructor (internal/run/run.go:other)",
		},
		{
			name: "a dot import of os/exec is reported at the import, since its names hide from the selector check",
			tree: fstest.MapFS{"internal/run/run.go": {Data: []byte(
				"package run\n\nimport . \"os/exec\"\n\nfunc other() { _ = Command(\"git\") }\n")}},
			want: "outside a scrubbed constructor (internal/run/run.go)",
		},
		{
			name: "the exec.Cmd type named in a signature and os.Args are not starts",
			tree: fstest.MapFS{"internal/run/run.go": {Data: []byte(
				"package run\n\nimport (\n\t\"os\"\n\t\"os/exec\"\n)\n\n" +
					"func other(cmd *exec.Cmd) []string { _ = os.Args; return cmd.Args }\n")}},
			wantNil: true,
		},
		{
			name:    "an exec call in a listed constructor passes",
			tree:    fstest.MapFS{"internal/run/run.go": {Data: []byte(runnerSrc)}},
			allowed: allowed,
			wantNil: true,
		},
		{
			name: "a listed method on a generic receiver passes, its type parameters dropped",
			tree: fstest.MapFS{"internal/run/run.go": {Data: []byte(
				"package run\n\nimport \"os/exec\"\n\ntype runner[T any] struct{}\n\n" +
					"func (r *runner[T]) start() *exec.Cmd { return exec.Command(\"git\") }\n")}},
			allowed: allowed,
			wantNil: true,
		},
		{
			name: "a method on a selector receiver is not matched by the plain function's allowed entry",
			tree: fstest.MapFS{"internal/run/run.go": {Data: []byte(
				"package run\n\nimport \"os/exec\"\n\n" +
					"func start() *exec.Cmd { return exec.Command(\"git\") }\n\n" +
					"func (r other.T) start() *exec.Cmd { return exec.Command(\"git\") }\n")}},
			allowed: map[string]bool{"internal/run/run.go:start": true},
			want:    "outside a scrubbed constructor (internal/run/run.go:?.start)",
		},
		{
			name: "a Command call on another package is not an exec call",
			tree: fstest.MapFS{"internal/run/run.go": {Data: []byte(
				"package run\n\nimport \"example.com/fakeexec\"\n\nfunc other() { _ = fakeexec.Command(\"git\") }\n")}},
			wantNil: true,
		},
		{
			name: "an exec call in a test file is not checked",
			tree: fstest.MapFS{
				"internal/run/run.go": {Data: []byte(clean)},
				"internal/run/run_test.go": {Data: []byte(
					"package run\n\nimport \"os/exec\"\n\nfunc helper() { _ = exec.Command(\"git\") }\n")},
			},
			wantNil: true,
		},
		{
			name:    "a listed constructor that makes no exec call is reported as stale",
			tree:    fstest.MapFS{"internal/run/run.go": {Data: []byte(clean)}},
			allowed: allowed,
			want:    "internal/run/run.go:runner.start is listed as a scrubbed constructor but makes no exec call",
		},
		{
			name: "a tree with no production files is refused, so the guard cannot pass on nothing",
			tree: fstest.MapFS{"internal/run/run_test.go": {Data: []byte(clean)}},
			want: "no production files",
		},
		{
			name:  "a root the walk cannot find is refused",
			tree:  fstest.MapFS{"internal/run/run.go": {Data: []byte(clean)}},
			roots: []string{"internal/missing"},
			want:  "walk the tree",
		},
		{
			name: "a production file that cannot be read is refused, not passed as clean",
			tree: execUnreadable{fstest.MapFS{"internal/run/run.go": {Data: []byte(clean)}}, "internal/run/run.go"},
			want: "walk the tree",
		},
		{
			name: "a production file that does not parse is refused",
			tree: fstest.MapFS{"internal/run/run.go": {Data: []byte("package run\n\nimport (\n")}},
			want: "walk the tree",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			roots := tc.roots
			if roots == nil {
				roots = []string{"internal/run"}
			}
			problems := execGuardProblems(tc.tree, roots, tc.allowed)
			if tc.wantNil {
				if len(problems) != 0 {
					t.Fatalf("problems = %v, want none", problems)
				}
				return
			}
			if len(problems) != 1 || !strings.Contains(problems[0], tc.want) {
				t.Fatalf("problems = %v, want one naming %q", problems, tc.want)
			}
		})
	}
}

// execUnreadable is a tree whose Open fails for one path, so a file the guard
// cannot read is an error, not a file it can pass over.
type execUnreadable struct {
	tree fstest.MapFS
	path string
}

func (u execUnreadable) Open(name string) (fs.File, error) {
	if name == u.path {
		return nil, fs.ErrPermission
	}
	return u.tree.Open(name)
}
