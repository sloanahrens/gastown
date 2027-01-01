package presubmit

import (
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// taggedSrc writes an integration-tagged test file with decls in order, so the
// first declaration is at line 5 and the second at line 7.
func taggedSrc(decls ...string) string { return integrationTag + testSrc(decls...) }

// The notRun reasons post-land prints; test-owned so a wording change fails.
const (
	wantNestedReason   = "in a nested module, outside the root build"
	wantUntaggedReason = "its build line does not require the integration tag"
	wantNoTestReason   = "no Test function added or changed"
	wantTmuxReason     = "its integration tests need tmux, which the ci-base image does not carry and the tier sweep's polecat image does"
	wantPgReason       = "its integration tests need PostgreSQL 17, which the ci-base image does not carry and the tier sweep's polecat image does (gt-jxiaot)"
)

// TestChangedIntegrationTests holds one row per rule for naming the integration
// tests a landing changed and the tagged files it cannot run.
func TestChangedIntegrationTests(t *testing.T) {
	t.Parallel()
	boom := fmt.Errorf("boom")
	// The excluded-file rows use a _plan9 name, not _darwin: plan9 is never the
	// host, so the row does not depend on the machine that runs the test.
	wantExcluded := "excluded by its build constraints on " + build.Default.GOOS
	tests := []struct {
		name       string
		git        planGit
		head       map[string]string
		readErr    error
		want       []RedBasePackage
		wantNotRun []string
		wantErr    string
	}{
		{"added and changed tests of two tagged files are named per package, sorted", planGit{fakeGit: fakeGit{
			diff:      "A\tpkg/a_test.go\nM\tpkg/b_test.go\nA\tother/c_test.go\n",
			mergeBase: "abc",
			atBase:    map[string]string{"pkg/b_test.go": taggedSrc("func TestD(t *testing.T) {}", "func TestC(t *testing.T) { t.Log(1) }")},
		}}, map[string]string{
			"pkg/a_test.go":   taggedSrc("func TestB(t *testing.T) {}", "func TestA(t *testing.T) {}"),
			"pkg/b_test.go":   taggedSrc("func TestD(t *testing.T) {}", "func TestC(t *testing.T) { t.Log(2) }"),
			"other/c_test.go": taggedSrc("func TestZ(t *testing.T) {}"),
		}, nil, []RedBasePackage{
			{"other", []string{"other/c_test.go"}, []RedBaseTest{{"TestZ", "other/c_test.go", 5}}},
			{"pkg", []string{"pkg/a_test.go", "pkg/b_test.go"}, []RedBaseTest{{"TestA", "pkg/a_test.go", 7}, {"TestB", "pkg/a_test.go", 5}, {"TestC", "pkg/b_test.go", 7}}},
		}, nil, ""},
		{"a change with no tagged test file gives no package", planGit{fakeGit: fakeGit{
			diff: "M\tpkg/a_test.go\nA\tpkg/impl.go\n", mergeBase: "abc",
			atBase: map[string]string{"pkg/a_test.go": testSrc("func TestA(t *testing.T) {}")},
		}}, map[string]string{"pkg/a_test.go": testSrc("func TestA(t *testing.T) { t.Log(1) }")}, nil, nil, nil, ""},
		{"a tagged file whose tests did not change gives no package", planGit{fakeGit: fakeGit{
			diff: "M\tpkg/a_test.go\n", mergeBase: "abc",
			atBase: map[string]string{"pkg/a_test.go": taggedSrc("func TestA(t *testing.T) {}")},
		}}, map[string]string{"pkg/a_test.go": taggedSrc("func TestA(t *testing.T) {}")}, nil, nil, nil, ""},
		{"a tagged file the integration build excludes is in notRun and gives no package", planGit{fakeGit: fakeGit{
			diff: "A\tpkg/a_plan9_test.go\n", mergeBase: "abc",
		}}, map[string]string{"pkg/a_plan9_test.go": taggedSrc("func TestA(t *testing.T) {}")}, nil, nil, []string{"pkg/a_plan9_test.go: " + wantExcluded}, ""},
		{"a modified tagged file in a sweep-only directory is in notRun and gives no package", planGit{fakeGit: fakeGit{
			diff:      "M\tinternal/beads/trackerclient/contract_integration_test.go\n",
			mergeBase: "abc",
			atBase:    map[string]string{"internal/beads/trackerclient/contract_integration_test.go": taggedSrc("func TestContract(t *testing.T) {}")},
		}}, map[string]string{
			"internal/beads/trackerclient/contract_integration_test.go": taggedSrc("func TestContract(t *testing.T) { t.Log(1) }"),
		}, nil, nil, []string{"internal/beads/trackerclient/contract_integration_test.go: " + wantPgReason}, ""},
		{"a modified tagged file with a changed constant gives every test of the file", planGit{fakeGit: fakeGit{
			diff: "M\tpkg/a_test.go\n", mergeBase: "abc",
			atBase: map[string]string{"pkg/a_test.go": taggedSrc("func TestA(t *testing.T) {}", "func TestB(t *testing.T) {}", `const patrol = "old"`)},
		}}, map[string]string{"pkg/a_test.go": taggedSrc("func TestA(t *testing.T) {}", "func TestB(t *testing.T) {}", `const patrol = "new"`)}, nil,
			[]RedBasePackage{{"pkg", []string{"pkg/a_test.go"}, []RedBaseTest{{"TestA", "pkg/a_test.go", 5}, {"TestB", "pkg/a_test.go", 7}}}}, nil, ""},
		{"a modified tagged file with a changed helper gives every test of the file", planGit{fakeGit: fakeGit{
			diff: "M\tpkg/a_test.go\n", mergeBase: "abc",
			atBase: map[string]string{"pkg/a_test.go": taggedSrc("func TestA(t *testing.T) {}", "func helper() { _ = 1 }")},
		}}, map[string]string{"pkg/a_test.go": taggedSrc("func TestA(t *testing.T) {}", "func helper() { _ = 2 }")}, nil,
			[]RedBasePackage{{"pkg", []string{"pkg/a_test.go"}, []RedBaseTest{{"TestA", "pkg/a_test.go", 5}}}}, nil, ""},
		{"a modified tagged file with a removed helper gives every test of the file", planGit{fakeGit: fakeGit{
			diff: "M\tpkg/a_test.go\n", mergeBase: "abc",
			atBase: map[string]string{"pkg/a_test.go": taggedSrc("func TestA(t *testing.T) {}", "func helper() {}")},
		}}, map[string]string{"pkg/a_test.go": taggedSrc("func TestA(t *testing.T) {}")}, nil,
			[]RedBasePackage{{"pkg", []string{"pkg/a_test.go"}, []RedBaseTest{{"TestA", "pkg/a_test.go", 5}}}}, nil, ""},
		{"a comment-only change to a tagged file gives no package", planGit{fakeGit: fakeGit{
			diff: "M\tpkg/a_test.go\n", mergeBase: "abc",
			atBase: map[string]string{"pkg/a_test.go": taggedSrc("// old comment", "func TestA(t *testing.T) {}")},
		}}, map[string]string{"pkg/a_test.go": taggedSrc("// new comment", "func TestA(t *testing.T) {}")}, nil, nil, nil, ""},
		{"an imports-only change to a tagged file gives no package", planGit{fakeGit: fakeGit{
			diff: "M\tpkg/a_test.go\n", mergeBase: "abc",
			atBase: map[string]string{"pkg/a_test.go": integrationTag + "package x\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n"},
		}}, map[string]string{"pkg/a_test.go": integrationTag + "package x\n\nimport (\n\t_ \"embed\"\n\t\"testing\"\n)\n\nfunc TestA(t *testing.T) {}\n"}, nil, nil, nil, ""},
		{"a modified tagged file whose head does not parse is an error naming it", planGit{fakeGit: fakeGit{
			diff: "M\tpkg/a_test.go\n", mergeBase: "abc",
			atBase: map[string]string{"pkg/a_test.go": taggedSrc("func TestA(t *testing.T) {}")},
		}}, map[string]string{"pkg/a_test.go": integrationTag + "package x\nfunc (\n"}, nil, nil, nil, "pkg/a_test.go"},
		{"an added tagged file in a sweep-only directory is in notRun and gives no package", planGit{fakeGit: fakeGit{
			diff: "A\tinternal/beads/trackerclient/contract_integration_test.go\n", mergeBase: "abc",
		}}, map[string]string{
			"internal/beads/trackerclient/contract_integration_test.go": taggedSrc("func TestContract(t *testing.T) {}"),
		}, nil, nil, []string{"internal/beads/trackerclient/contract_integration_test.go: " + wantPgReason}, ""},
		{"an untagged file in a sweep-only directory gives no package and is not in notRun", planGit{fakeGit: fakeGit{
			diff:      "M\tinternal/beads/trackerclient/unit_test.go\n",
			mergeBase: "abc",
			atBase:    map[string]string{"internal/beads/trackerclient/unit_test.go": testSrc("func TestUnit(t *testing.T) {}")},
		}}, map[string]string{
			"internal/beads/trackerclient/unit_test.go": testSrc("func TestUnit(t *testing.T) { t.Log(1) }"),
		}, nil, nil, nil, ""},
		{"a sweep-only tagged file does not hide a tagged test in another package", planGit{fakeGit: fakeGit{
			diff:      "M\tinternal/beads/trackerclient/contract_integration_test.go\nA\tpkg/a_test.go\n",
			mergeBase: "abc",
			atBase:    map[string]string{"internal/beads/trackerclient/contract_integration_test.go": taggedSrc("func TestContract(t *testing.T) {}")},
		}}, map[string]string{
			"internal/beads/trackerclient/contract_integration_test.go": taggedSrc("func TestContract(t *testing.T) { t.Log(1) }"),
			"pkg/a_test.go": taggedSrc("func TestA(t *testing.T) {}"),
		}, nil, []RedBasePackage{
			{"pkg", []string{"pkg/a_test.go"}, []RedBaseTest{{"TestA", "pkg/a_test.go", 5}}},
		}, []string{"internal/beads/trackerclient/contract_integration_test.go: " + wantPgReason}, ""},
		{"a nested module's tagged file and an excluded file are in notRun, sorted", planGit{
			fakeGit: fakeGit{diff: "A\tplugins/x_test.go\nA\tpkg/a_plan9_test.go\n", mergeBase: "abc"},
			modules: []string{"plugins/go.mod"},
		}, map[string]string{
			"plugins/x_test.go":   taggedSrc("func TestA(t *testing.T) {}"),
			"pkg/a_plan9_test.go": taggedSrc("func TestB(t *testing.T) {}"),
		}, nil, nil, []string{"pkg/a_plan9_test.go: " + wantExcluded, "plugins/x_test.go: " + wantNestedReason}, ""},
		{"an excluded file, a sweep-only file and a nested module's file are listed with path and reason, sorted", planGit{
			fakeGit: fakeGit{diff: "A\tplugins/x_test.go\nA\tinternal/beads/trackerclient/c_integration_test.go\nA\tpkg/a_plan9_test.go\n", mergeBase: "abc"},
			modules: []string{"plugins/go.mod"},
		}, map[string]string{
			"plugins/x_test.go": taggedSrc("func TestA(t *testing.T) {}"),
			"internal/beads/trackerclient/c_integration_test.go": taggedSrc("func TestC(t *testing.T) {}"),
			"pkg/a_plan9_test.go":                                taggedSrc("func TestB(t *testing.T) {}"),
		}, nil, nil, []string{"internal/beads/trackerclient/c_integration_test.go: " + wantPgReason, "pkg/a_plan9_test.go: " + wantExcluded, "plugins/x_test.go: " + wantNestedReason}, ""},
		{"a changed internal/tmux integration test gives no package and is listed with the tmux reason", planGit{fakeGit: fakeGit{
			diff:      "M\tinternal/tmux/kill_integration_test.go\n",
			mergeBase: "abc",
			atBase:    map[string]string{"internal/tmux/kill_integration_test.go": taggedSrc("func TestKill(t *testing.T) {}")},
		}}, map[string]string{
			"internal/tmux/kill_integration_test.go": taggedSrc("func TestKill(t *testing.T) { t.Log(1) }"),
		}, nil, nil, []string{"internal/tmux/kill_integration_test.go: " + wantTmuxReason}, ""},
		{"an _integration_test.go without the integration build line is listed with the tag reason and gives no package", planGit{fakeGit: fakeGit{
			diff:      "M\tpkg/a_integration_test.go\n",
			mergeBase: "abc",
			atBase:    map[string]string{"pkg/a_integration_test.go": testSrc("func TestA(t *testing.T) {}")},
		}}, map[string]string{
			"pkg/a_integration_test.go": testSrc("func TestA(t *testing.T) { t.Log(1) }"),
		}, nil, nil, []string{"pkg/a_integration_test.go: " + wantUntaggedReason}, ""},
		{"a tagged _integration_test.go with a changed helper and no Test function is listed with the no-test reason", planGit{fakeGit: fakeGit{
			diff:      "M\tpkg/a_integration_test.go\n",
			mergeBase: "abc",
			atBase:    map[string]string{"pkg/a_integration_test.go": taggedSrc("func helper() {}")},
		}}, map[string]string{
			"pkg/a_integration_test.go": taggedSrc("func helper() { _ = 1 }"),
		}, nil, nil, []string{"pkg/a_integration_test.go: " + wantNoTestReason}, ""},
		{"a nested module's _integration_test.go without the integration build line is listed with the tag reason", planGit{
			fakeGit: fakeGit{diff: "A\tplugins/u_integration_test.go\n"},
			modules: []string{"plugins/go.mod"},
		}, map[string]string{"plugins/u_integration_test.go": testSrc("func TestA(t *testing.T) {}")}, nil, nil, []string{"plugins/u_integration_test.go: " + wantUntaggedReason}, ""},
		{"an untagged nested module file is in neither", planGit{
			fakeGit: fakeGit{diff: "A\tplugins/u_test.go\n"},
			modules: []string{"plugins/go.mod"},
		}, map[string]string{"plugins/u_test.go": testSrc("func TestA(t *testing.T) {}")}, nil, nil, nil, ""},
		{"a failed file list is an error", planGit{fakeGit: fakeGit{diffErr: boom}}, nil, nil, nil, nil, "git diff"},
		{"a failed merge-base read is an error", planGit{fakeGit: fakeGit{diff: "A\tpkg/a_test.go\n", mergeBase: "abc", mergeErr: boom}}, nil, nil, nil, nil, "merge-base"},
		{"a merge-base that prints nothing is an error", planGit{fakeGit: fakeGit{diff: "A\tpkg/a_test.go\n"}}, nil, nil, nil, nil, "git merge-base main HEAD: no common ancestor"},
		{"a failed head read is an error", planGit{fakeGit: fakeGit{diff: "A\tpkg/a_test.go\n", mergeBase: "abc"}}, nil, boom, nil, nil, "reading pkg/a_test.go"},
		{"a head that does not parse is an error", planGit{fakeGit: fakeGit{diff: "A\tpkg/a_test.go\n", mergeBase: "abc"}}, map[string]string{"pkg/a_test.go": integrationTag + "package x\nfunc (\n"}, nil, nil, nil, "pkg/a_test.go"},
		{"a failed merge-base file read is an error", planGit{fakeGit: fakeGit{diff: "M\tpkg/a_test.go\n", mergeBase: "abc"}}, map[string]string{"pkg/a_test.go": taggedSrc("func TestA(t *testing.T) {}")}, nil, nil, nil, "merge base"},
		{"a failed nested module read is an error", planGit{fakeGit: fakeGit{diff: "A\tplugins/x_test.go\n"}, modules: []string{"plugins/go.mod"}}, nil, boom, nil, nil, "reading plugins/x_test.go"},
		{"a failed build check is an error", planGit{fakeGit: fakeGit{diff: "A\tpkg/a_test.go\n", mergeBase: "abc"}}, map[string]string{"pkg/a_test.go": "//go:build integration && (\n\npackage x\n"}, nil, nil, nil, "build constraints"},
		{"a base that does not parse is an error", planGit{fakeGit: fakeGit{diff: "M\tpkg/a_test.go\n", mergeBase: "abc", atBase: map[string]string{"pkg/a_test.go": "package x\nfunc (\n"}}}, map[string]string{"pkg/a_test.go": taggedSrc("func TestA(t *testing.T) {}")}, nil, nil, nil, "pkg/a_test.go"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g := tt.git
			got, notRun, err := ChangedIntegrationTests(g.run, planReader(tt.head, tt.readErr), "main")
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want one naming %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ChangedIntegrationTests: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) || !slices.Equal(notRun, tt.wantNotRun) {
				t.Errorf("packages = %+v, want %+v; notRun = %v, want %v", got, tt.want, notRun, tt.wantNotRun)
			}
		})
	}
}

// TestNonTestDeclChangedReportsAPrintFailure: a declaration the printer cannot print fails the check, naming the file, rather than reading as unchanged.
func TestNonTestDeclChangedReportsAPrintFailure(t *testing.T) {
	t.Parallel()
	src := []byte(taggedSrc("func helper() {}"))
	_, err := nonTestDeclChanged("pkg/a_test.go", src, src, func(io.Writer, ast.Decl) error { return errors.New("printer failed") })
	if err == nil || !strings.Contains(err.Error(), "pkg/a_test.go: printing declaration") {
		t.Errorf("error = %v, want one naming pkg/a_test.go and the print failure", err)
	}
}
