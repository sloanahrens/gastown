package testpolicy

import (
	"go/token"
	"strings"
	"testing"
)

func TestWriteFindings(t *testing.T) {
	t.Parallel() // unit tier: in-memory buffer, no I/O
	cases := []struct {
		name string
		vs   []Violation
		want string
	}{
		{"empty slice writes nothing", nil, ""},
		{
			"one violation is one unindented line",
			[]Violation{{Pos: token.Position{Filename: "a/a_test.go", Line: 12, Column: 3}, Rule: RuleParallel, Msg: "TestA does not call t.Parallel()"}},
			"a/a_test.go:12:3: [parallel] TestA does not call t.Parallel()\n",
		},
		{
			"violations keep slice order",
			[]Violation{
				{Pos: token.Position{Filename: "b/b_test.go", Line: 7, Column: 2}, Rule: RuleNoSleep, Msg: "calls time.Sleep"},
				{Pos: token.Position{Filename: "a/a_test.go", Line: 9, Column: 1}, Rule: RuleNoEnv, Msg: "calls os.Setenv"},
			},
			"b/b_test.go:7:2: [no-sleep] calls time.Sleep\na/a_test.go:9:1: [no-env] calls os.Setenv\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf strings.Builder
			writeFindings(&buf, tc.vs)
			if got := buf.String(); got != tc.want {
				t.Errorf("writeFindings = %q, want %q", got, tc.want)
			}
		})
	}
}
