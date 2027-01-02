package presubmit

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestHookTests(t *testing.T) {
	t.Parallel()
	rule := []string{"test", "-tags", "integration", "-count=1", "-run", "^TestIntegrationPrePush", "./internal/makegate"}
	makegateRule := []string{"test", "-tags", "integration", "-count=1", "-run", "^Test", "./internal/makegate"}
	wantArgs := []string{"-c", "core.quotePath=false", "diff", "--no-color", "--no-ext-diff", "--name-status", "--no-renames", "--end-of-options", "main...HEAD"}
	for _, tt := range []struct {
		name, base, diff string
		err              error
		want             [][]string
		wantErr          string
	}{
		{"hook modified", "main", "M\t.githooks/pre-push\n", nil, [][]string{rule}, ""},
		{"hook added", "main", "A\t.githooks/new\n", nil, [][]string{rule}, ""},
		{"rename out of .githooks", "main", "D\t.githooks/pre-push\nA\tother/pre-push\n", nil, [][]string{rule}, ""},
		{"root Makefile modified", "main", "M\tMakefile\n", nil, [][]string{makegateRule}, ""},
		{"hook and Makefile modified", "main", "M\t.githooks/pre-push\nM\tMakefile\n", nil, [][]string{rule, makegateRule}, ""},
		{"deploy Makefile modified", "main", "M\tdeploy/Makefile\n", nil, nil, ""},
		{"only the makegate test changed", "main", "M\tinternal/makegate/prepush_integration_test.go\n", nil, nil, ""},
		{"empty base", "", "", nil, nil, "empty base"},
		{"failed diff", "main", "", fmt.Errorf("boom"), nil, "git diff"},
		{"unreadable line", "main", "garbage\n", nil, nil, "unreadable"},
		{"quoted path", "main", "A\t\"caf\\303\\251\"\n", nil, nil, "quoted"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var gotArgs []string
			got, err := HookTestArgs(func(a []string) ([]byte, error) { gotArgs = a; return []byte(tt.diff), tt.err }, tt.base)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("HookTestArgs(%q) error = %v, want one mentioning %q", tt.base, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("HookTestArgs() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("HookTestArgs() = %q, want %q", got, tt.want)
			}
			if !slices.Equal(gotArgs, wantArgs) {
				t.Errorf("git args = %q, want %q", gotArgs, wantArgs)
			}
		})
	}
}
