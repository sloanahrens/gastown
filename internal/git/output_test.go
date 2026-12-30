package git

import (
	"slices"
	"testing"
)

// TestGitOutput: Output passes its args through the exec seam, keeps stdout's
// whitespace, and returns no bytes when the exec fails.
func TestGitOutput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		stdout string
		err    error
		want   string
	}{
		{stdout: " M README.md\n\n", want: " M README.md\n\n"},
		{stdout: "partial", err: gitExit(1)},
	} {
		var got ExecCall
		g := NewGitWithExec(t.TempDir(), func(c ExecCall) (string, string, error) {
			got = c
			return tc.stdout, "fatal: boom\n", tc.err
		})
		out, err := g.Output([]string{"status", "--porcelain"})
		if (err != nil) != (tc.err != nil) || string(out) != tc.want {
			t.Errorf("Output = %q, %v; want %q, error %v", out, err, tc.want, tc.err != nil)
		}
		if !slices.Equal(got.Args(), []string{"status", "--porcelain"}) {
			t.Errorf("runner args = %q, want [status --porcelain]", got.Args())
		}
	}
}
