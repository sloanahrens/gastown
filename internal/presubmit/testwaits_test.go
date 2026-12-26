package presubmit

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// waitDiff writes the -U0 diff that records each numbered line of src as added
// to path, one hunk per line.
func waitDiff(path, src string, added ...int) string {
	lines := strings.Split(src, "\n")
	var adds []addition
	for _, n := range added {
		adds = append(adds, addition{path: path, start: n, lines: []string{lines[n-1]}})
	}
	return unifiedDiff(adds...)
}

// src writes a test file whose function body is lines, one per line from line 4.
func src(lines ...string) string {
	return "package x\n\nfunc F(t *testing.T) {\n" + strings.Join(lines, "\n") + "\n}\n"
}

// srcImport is src with the import added, so its body lines start at line 6.
func srcImport(name, path string, lines ...string) string {
	imp := fmt.Sprintf("import %q", path)
	if name != "" {
		imp = fmt.Sprintf("import %s %q", name, path)
	}
	return "package x\n\n" + imp + "\n\nfunc F(t *testing.T) {\n" + strings.Join(lines, "\n") + "\n}\n"
}

// waitFiles answers FileReader from canned file contents.
func waitFiles(files map[string]string) FileReader {
	return func(p string) ([]byte, error) {
		file, ok := files[p]
		if !ok {
			return nil, fmt.Errorf("no canned content for %s", p)
		}
		return []byte(file), nil
	}
}

// TestJudgeTestWaits judges each kind of unbounded wait, the select exemption,
// and the rule that only added test lines are judged (gt-4ndz7z).
func TestJudgeTestWaits(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		path  string
		src   string
		added []int
		want  []int
	}{
		{"a bare receive is a finding", "", src("\t<-ch"), []int{4}, []int{4}},
		{"a receive in a select with a deadline case is not", "", src("\tselect {", "\tcase <-ch:", "\tcase <-after():", "\t}"), []int{5, 6}, nil},
		{"a receive in a select with one case is still a finding", "", src("\tselect {", "\tcase <-ch:", "\t}"), []int{5}, []int{5}},
		{"a default clause is a second case", "", src("\tselect {", "\tcase <-ch:", "\tdefault:", "\t}"), []int{5}, nil},
		{"an added wg.Wait is a finding", "", src("\twg.Wait()"), []int{4}, []int{4}},
		{"an added cmd.Wait is a finding", "", src("\tcmd.Wait()"), []int{4}, []int{4}},
		{"an added Wait on a receiver of another type is a finding", "", src("\tserver.Wait()"), []int{4}, []int{4}},
		{"a Wait already on the base is not judged", "", src("\twg.Wait()", "\twg.Add(1)"), []int{5}, nil},
		{"a for loop with no condition is a finding", "", src("\tfor {", "\t}"), []int{4}, []int{4}},
		{"a for loop with a condition is not", "", src("\tfor i := 0; i < 3; i++ {", "\t}"), []int{4}, nil},
		{"a for range that names no element is a finding", "", src("\tfor range ch {", "\t}"), []int{4}, []int{4}},
		{"a for range over an integer literal is not", "", src("\tfor range 3 {", "\t}"), []int{4}, nil},
		{"a for range over an int table field is not", "", src("\ttests := []struct{ ticks int }{{ticks: 3}}", "\tfor _, tt := range tests {", "\t\tfor range tt.ticks {", "\t\t}", "\t}"), []int{6}, nil},
		{"a for range over a channel table field is a finding", "", src("\ttests := []struct{ ch chan int }{{}}", "\tfor _, tt := range tests {", "\t\tfor range tt.ch {", "\t\t}", "\t}"), []int{6}, []int{6}},
		{"a for range over an int field another struct types as a channel is a finding", "", src("\ta := struct{ n int }{}", "\tb := struct{ n chan int }{}", "\t_, _ = a, b", "\tfor range a.n {", "\t}"), []int{7}, []int{7}},
		{"a for range over an int field of a struct outside the function is a finding", "", "package x\n\ntype cfg struct{ ticks int }\n\nfunc F(t *testing.T) {\n\tfor range tt.ticks {\n\t}\n}\n", []int{6}, []int{6}},
		{"a for range over an int field of a var table is not", "", src("\tvar tests = []struct{ ticks int }{{ticks: 3}}", "\tfor _, tt := range tests {", "\t\tfor range tt.ticks {", "\t\t}", "\t}"), []int{6}, nil},
		{"a for range over an int field of a map table is not", "", src("\ttests := map[string]struct{ ticks int }{\"a\": {ticks: 3}}", "\tfor _, tt := range tests {", "\t\tfor range tt.ticks {", "\t\t}", "\t}"), []int{6}, nil},
		{"a for range over an int field of a table type declared in the function is not", "", src("\ttype row struct{ ticks int }", "\ttests := []row{{ticks: 3}}", "\tfor _, tt := range tests {", "\t\tfor range tt.ticks {", "\t\t}", "\t}"), []int{7}, nil},
		{"a for range over a slice table field is not", "", src("\ttests := []struct{ want []int }{{want: []int{1}}}", "\tfor _, tt := range tests {", "\t\tfor range tt.want {", "\t\t}", "\t}"), []int{6}, nil},
		{"a for range over an array table field is not", "", src("\ttests := []struct{ want [3]int }{{}}", "\tfor _, tt := range tests {", "\t\tfor range tt.want {", "\t\t}", "\t}"), []int{6}, nil},
		{"a for range over a map table field is a finding", "", src("\ttests := []struct{ want map[string]int }{{}}", "\tfor _, tt := range tests {", "\t\tfor range tt.want {", "\t\t}", "\t}"), []int{6}, []int{6}},
		{"a for range over a map literal is a finding", "", src("\tfor range map[string]int{\"a\": 1} {", "\t}"), []int{4}, []int{4}},
		{"a for range over a map parameter is a finding", "", "package x\n\nfunc F(t *testing.T, m map[string]int) {\n\tfor range m {\n\t}\n}\n", []int{4}, []int{4}},
		{"a for range over a name with a written map type is a finding", "", src("\tvar m map[string]int", "\tfor range m {", "\t}"), []int{5}, []int{5}},
		{"a for range over a slice literal is not", "", src("\tfor range []int{1, 2} {", "\t}"), []int{4}, nil},
		{"a for range over a direct array literal is not", "", src("\tfor range [3]int{} {", "\t}"), []int{4}, nil},
		{"a for range over a name from a slice literal is not", "", src("\txs := []int{1, 2}", "\tfor range xs {", "\t}"), []int{5}, nil},
		{"a for range over a name from a var slice literal is not", "", src("\tvar xs = []int{1, 2}", "\tfor range xs {", "\t}"), []int{5}, nil},
		{"a for range over a name from make of a slice is not", "", src("\txs := make([]int, 3)", "\tfor range xs {", "\t}"), []int{5}, nil},
		{"a for range over a name from make of a map is a finding", "", src("\tm := make(map[string]int)", "\tfor range m {", "\t}"), []int{5}, []int{5}},
		{"a for range over a name with a written slice type is not", "", src("\tvar xs []int", "\tfor range xs {", "\t}"), []int{5}, nil},
		{"a for range over a slice parameter is not", "", "package x\n\nfunc F(t *testing.T, xs []int) {\n\tfor range xs {\n\t}\n}\n", []int{4}, nil},
		{"a for range over a name from an integer literal is not", "", src("\tn := 3", "\tfor range n {", "\t}"), []int{5}, nil},
		{"a for range over a name from make of a channel is a finding", "", src("\tch := make(chan int)", "\tfor range ch {", "\t}"), []int{5}, []int{5}},
		{"a for range over a func parameter is a finding", "", "package x\n\nfunc F(t *testing.T, fn func()) {\n\tfor range fn {\n\t}\n}\n", []int{4}, []int{4}},
		{"a for range over a composite literal of a named type is a finding", "", "package x\n\ntype ids []int\n\nfunc F(t *testing.T) {\n\tfor range (ids{}) {\n\t}\n}\n", []int{6}, []int{6}},
		{"a for range over a name from a composite literal of a named type is a finding", "", "package x\n\ntype ids []int\n\nfunc F(t *testing.T) {\n\txs := ids{1, 2}\n\tfor range xs {\n\t}\n}\n", []int{7}, []int{7}},
		{"a for range over an int field of a ranged table of a type declared outside the function is a finding", "",
			"package x\n\ntype outside struct{ ticks int }\n\nfunc F(t *testing.T) {\n\tfor _, tt := range []outside{{}} {\n\t\tfor range tt.ticks {\n\t\t}\n\t}\n}\n",
			[]int{7}, []int{7}},
		{"a for range over an int field of a local struct is a finding", "", src("\ttt := struct{ ticks int }{ticks: 3}", "\tfor range tt.ticks {", "\t}"), []int{5}, []int{5}},
		{"a for range over an int field of a parameter is a finding", "", "package x\n\nfunc F(t *testing.T, tt struct{ ticks int }) {\n\tfor range tt.ticks {\n\t}\n}\n", []int{4}, []int{4}},
		{"a for range over an int field of a table built by a call is a finding", "", src("\ttests := table()", "\tfor _, tt := range tests {", "\t\tfor range tt.ticks {", "\t\t}", "\t}"), []int{6}, []int{6}},
		{"a for range over an int field of a pointer table element is a finding", "", src("\ttests := []*struct{ ticks int }{{}}", "\tfor _, tt := range tests {", "\t\tfor range tt.ticks {", "\t\t}", "\t}"), []int{6}, []int{6}},
		{"a for range over an int field of a key variable is a finding", "", src("\ttests := []struct{ ticks int }{{ticks: 3}}", "\tfor tt := range tests {", "\t\tfor range tt.ticks {", "\t\t}", "\t}"), []int{6}, []int{6}},
		{"a for range over a selector field of a table element is a finding", "", src("\ttests := []struct{ sub struct{ ticks int } }{{}}", "\tfor _, tt := range tests {", "\t\tfor range tt.sub.ticks {", "\t\t}", "\t}"), []int{6}, []int{6}},
		{"a for range over a channel field of a type declared outside the function is a finding", "",
			"package x\n\ntype outside struct{ items chan int }\n\nfunc F(t *testing.T) {\n" +
				"\ttests := []struct{ items int }{{items: 3}}\n\tfor _, x := range []outside{{}} {\n\t\tfor range x.items {\n\t\t}\n\t}\n}\n",
			[]int{8}, []int{8}},
		{"a for range over a name that names no element is a finding", "", src("\tfor range n {", "\t}"), []int{4}, []int{4}},
		{"a for range over a call that names no element is a finding", "", src("\tfor range waits() {", "\t}"), []int{4}, []int{4}},
		{"a for range that binds the element is not", "", src("\tfor _, tt := range tests {", "\t\t_ = tt", "\t}"), []int{4}, nil},
		{"a for loop inside a select with a second case is not", "", src("\tselect {", "\tcase <-ch:", "\tdefault:", "\t\tfor {", "\t\t}", "\t}"), []int{7}, nil},
		{"a loop and a receive on one line are one finding", "", src("\tfor { <-ch }"), []int{4}, []int{4}},
		{"an added line that is not a wait is judged but not a finding", "", src("\tx := 1"), []int{4}, nil},
		{"a wait in a non-test file is not judged", "x.go", src("\t<-ch"), []int{4}, nil},
		{"a synctest.Wait importing the package is the bubble barrier, not a finding", "", srcImport("", "testing/synctest", "\tsynctest.Wait()"), []int{6}, nil},
		{"a synctest.Wait with no such import is a finding", "", src("\tsynctest.Wait()"), []int{4}, []int{4}},
		{"a synctest.Wait under another import name is a finding", "", srcImport("st", "testing/synctest", "\tsynctest.Wait()"), []int{6}, []int{6}},
		{"a wg.Wait in a file importing synctest is still a finding", "", srcImport("", "testing/synctest", "\twg.Wait()"), []int{6}, []int{6}},
		{"a Wait inside the synctest.Test bubble is not a finding", "", srcImport("", "testing/synctest", "\tsynctest.Test(t, func(t *testing.T) {", "\t\treq.Wait()", "\t})"), []int{7}, nil},
		{"a Wait after the synctest.Test bubble is a finding", "", srcImport("", "testing/synctest", "\tsynctest.Test(t, func(t *testing.T) {", "\t\t_ = t", "\t})", "\treq.Wait()"), []int{9}, []int{9}},
		{"a Wait in a goroutine inside the bubble is not a finding", "", srcImport("", "testing/synctest", "\tsynctest.Test(t, func(t *testing.T) {", "\t\tgo func() {", "\t\t\treq.Wait()", "\t\t}()", "\t})"), []int{8}, nil},
		{"a wg.Wait inside the bubble is not a finding", "", srcImport("", "testing/synctest", "\tsynctest.Test(t, func(t *testing.T) {", "\t\twg.Wait()", "\t})"), []int{7}, nil},
		{"a Wait inside synctest.Test's literal without the import is a finding", "", src("\tsynctest.Test(t, func(t *testing.T) {", "\t\treq.Wait()", "\t})"), []int{5}, []int{5}},
		{"a Wait inside synctest.Test's literal under another import name is a finding", "", srcImport("st", "testing/synctest", "\tsynctest.Test(t, func(t *testing.T) {", "\t\treq.Wait()", "\t})"), []int{7}, []int{7}},
		{"a bare receive inside the bubble is still a finding", "", srcImport("", "testing/synctest", "\tsynctest.Test(t, func(t *testing.T) {", "\t\t<-ch", "\t})"), []int{7}, []int{7}},
		{"a for loop inside the bubble is still a finding", "", srcImport("", "testing/synctest", "\tsynctest.Test(t, func(t *testing.T) {", "\t\tfor {", "\t\t}", "\t})"), []int{7}, []int{7}},
		{"a bare receive beside the test context's Done is a finding on both lines", "", src("\tselect {", "\tcase <-ch:", "\tcase <-t.Context().Done():", "\t}"), []int{5, 6}, []int{5, 6}},
		{"a bare receive beside the test context's Done and a deadline case is not", "", src("\tselect {", "\tcase <-ch:", "\tcase <-t.Context().Done():", "\tcase <-after():", "\t}"), []int{5, 6, 7}, nil},
		{"a bare receive beside a default clause is not", "", src("\tselect {", "\tcase <-ch:", "\tdefault:", "\t}"), []int{5}, nil},
		{"a bare receive beside a receive from a context variable's Done is not", "", src("\tselect {", "\tcase <-ch:", "\tcase <-ctx.Done():", "\t}"), []int{5}, nil},
		{"a bound receive beside the test context's Done is a finding on both lines", "", src("\tselect {", "\tcase v := <-ch:", "\tcase <-t.Context().Done():", "\t}"), []int{5, 6}, []int{5, 6}},
		{"a select whose only clauses are test context Done receives is a finding", "", src("\tselect {", "\tcase <-t.Context().Done():", "\tcase <-t.Context().Done():", "\t}"), []int{5, 6}, []int{5, 6}},
		{"two bare receives beside each other are a finding on both lines", "", src("\tselect {", "\tcase <-a:", "\tcase <-b:", "\t}"), []int{5, 6}, []int{5, 6}},
		{"a bare receive beside a timer's C is not", "", src("\tselect {", "\tcase <-ch:", "\tcase <-timer.C:", "\t}"), []int{5, 6}, nil},
		{"a bare receive beside the Done of a derived context is a finding", "", src("\tctx := t.Context()", "\tselect {", "\tcase <-ch:", "\tcase <-ctx.Done():", "\t}"), []int{6, 7}, []int{6, 7}},
		{"a bare receive beside the Done of a context canceled from the test's is a finding", "", src("\tctx, cancel := context.WithCancel(t.Context())", "\tselect {", "\tcase <-ch:", "\tcase <-ctx.Done():", "\t}"), []int{6, 7}, []int{6, 7}},
		{"a bare receive beside the Done of a context with a timeout is not", "", src("\tctx, cancel := context.WithTimeout(t.Context(), d)", "\tselect {", "\tcase <-ch:", "\tcase <-ctx.Done():", "\t}"), []int{6, 7}, nil},
		{"a send beside the test context's Done is not", "", src("\tselect {", "\tcase out <- v:", "\tcase <-t.Context().Done():", "\t}"), []int{5, 6}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := tt.path
			if path == "" {
				path = "x_test.go"
			}
			res, err := JudgeTestWaits(strings.NewReader(waitDiff(path, tt.src, tt.added...)), waitFiles(map[string]string{path: tt.src}))
			if err != nil {
				t.Fatalf("JudgeTestWaits: %v", err)
			}
			var got []int
			for _, f := range res.Findings {
				got = append(got, f.Line)
				if want := strings.TrimSpace(strings.Split(tt.src, "\n")[f.Line-1]); f.Path != path || f.Text != want {
					t.Errorf("finding = %s:%d %q, want %s:%d %q", f.Path, f.Line, f.Text, path, f.Line, want)
				}
			}
			wantJudged := 0
			if strings.HasSuffix(path, "_test.go") {
				wantJudged = len(tt.added)
			}
			if !slices.Equal(got, tt.want) || res.Judged != wantJudged {
				t.Errorf("findings %v with %d line(s) judged, want %v with %d", got, res.Judged, tt.want, wantJudged)
			}
		})
	}
}

// TestJudgeTestWaitsNamesATestContextDoneArm: a wait in a select that holds the test context's Done, direct or through a
// derived context, is marked, since that arm ends only when the test does (gt-13rkmi).
func TestJudgeTestWaitsNamesATestContextDoneArm(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		src     string
		added   []int
		want    []int
		wantTCD bool
	}{
		{"a receive beside the test context's Done is marked", src("\tselect {", "\tcase <-ch:", "\tcase <-t.Context().Done():", "\t}"), []int{5}, []int{5}, true},
		{"a receive beside the Done of a derived context is marked", src("\tctx := t.Context()", "\tselect {", "\tcase <-ch:", "\tcase <-ctx.Done():", "\t}"), []int{6}, []int{6}, true},
		{"a receive beside a deadline case is not flagged", src("\tselect {", "\tcase <-ch:", "\tcase <-time.After(d):", "\t}"), []int{5}, nil, false},
		{"a bare receive with no select is not marked", src("\t<-ch"), []int{4}, []int{4}, false},
		{"a receive beside a data channel is not marked", src("\tselect {", "\tcase <-ch:", "\tcase <-other:", "\t}"), []int{5}, []int{5}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res, err := JudgeTestWaits(strings.NewReader(waitDiff("x_test.go", tt.src, tt.added...)), waitFiles(map[string]string{"x_test.go": tt.src}))
			if err != nil {
				t.Fatalf("JudgeTestWaits: %v", err)
			}
			var got []int
			for _, f := range res.Findings {
				got = append(got, f.Line)
				if f.TestContextDone != tt.wantTCD {
					t.Errorf("finding %d TestContextDone = %v, want %v", f.Line, f.TestContextDone, tt.wantTCD)
				}
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("findings %v, want %v", got, tt.want)
			}
		})
	}
}

// TestJudgeTestWaitsCountsEveryAddedTestLine: the judged count covers every added line across the test files, so a report states how much it read.
func TestJudgeTestWaitsCountsEveryAddedTestLine(t *testing.T) {
	t.Parallel()
	recv, other := src("\t<-ch"), src("\tx := 1", "\ty := 2")
	diff := waitDiff("a_test.go", recv, 4) + waitDiff("b_test.go", other, 4, 5) + waitDiff("x.go", recv, 4)
	res, err := JudgeTestWaits(strings.NewReader(diff), waitFiles(map[string]string{"a_test.go": recv, "b_test.go": other}))
	if err != nil {
		t.Fatalf("JudgeTestWaits: %v", err)
	}
	if res.Judged != 3 || len(res.Findings) != 1 || res.Findings[0].Path != "a_test.go" || res.Findings[0].Line != 4 {
		t.Errorf("judged %d line(s), findings %v; want 3 lines and only a_test.go:4", res.Judged, res.Findings)
	}
}

// TestJudgeTestWaitsRefusesWhatItCannotJudge: an unreadable input fails the check rather than passing as a clean branch (gt-4ndz7z).
func TestJudgeTestWaitsRefusesWhatItCannotJudge(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		diff  string
		files map[string]string
		want  string
	}{
		{"an unreadable hunk header", "+++ b/a_test.go\n@@ nonsense @@\n+<-ch\n", nil, "unreadable hunk header"},
		{"a changed path git quoted", "+++ \"b/x_test.go\"\n@@ -0,0 +1,1 @@\n+<-ch\n", nil, "quoted a changed path"},
		{"a test file that cannot be read", waitDiff("a_test.go", src("\t<-ch"), 4), nil, "reading a_test.go"},
		{"a test file that does not parse", waitDiff("a_test.go", src("\t<-ch"), 4), map[string]string{"a_test.go": "package x\nfunc (\n"}, "a_test.go:"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := JudgeTestWaits(strings.NewReader(tt.diff), waitFiles(tt.files))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

// TestReadDiffReportsAFailedGit: a git that fails fails the check with an error naming the range, never a wait (gt-4ndz7z).
func TestReadDiffReportsAFailedGit(t *testing.T) {
	t.Parallel()
	boom := errors.New("exit status 128")
	_, err := ReadDiff(func([]string) ([]byte, error) { return nil, boom }, "origin/main")
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "origin/main...HEAD") {
		t.Errorf("error = %v, want it to wrap git's failure and name the range", err)
	}
}

// TestReadDiffRefusesAnEmptyBase: an empty base is refused before git runs, rather than diffing HEAD against itself
// and passing as a clean branch (gt-whjd81).
func TestReadDiffRefusesAnEmptyBase(t *testing.T) {
	t.Parallel()
	_, err := ReadDiff(func([]string) ([]byte, error) {
		t.Error("git ran for an empty base")
		return nil, nil
	}, "")
	if err == nil || !strings.Contains(err.Error(), "empty base") {
		t.Errorf("error = %v, want one naming the empty base", err)
	}
}

// TestWaitFormsNamedByTheDirective runs every go testwaits-accepted block in the committed polecat directive through
// JudgeTestWaits, so the directive names only wait forms the gate accepts (gt-f5bkea).
func TestWaitFormsNamedByTheDirective(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", ".gastown", "directives", "polecat.md"))
	if err != nil {
		t.Fatalf("read the polecat directive: %v", err)
	}
	blocks := acceptedWaitBlocks(string(data))
	if len(blocks) < 2 {
		t.Fatalf("the polecat directive has %d go testwaits-accepted block(s), want at least 2", len(blocks))
	}
	for i, body := range blocks {
		src := "package x\n\nimport \"testing/synctest\"\n\nfunc F(t *testing.T) {\n" + body + "\n}\n"
		added := make([]int, strings.Count(src, "\n"))
		for n := range added {
			added[n] = n + 1
		}
		res, err := JudgeTestWaits(strings.NewReader(waitDiff("x_test.go", src, added...)), waitFiles(map[string]string{"x_test.go": src}))
		if err != nil {
			t.Fatalf("block %d: JudgeTestWaits: %v", i+1, err)
		}
		if len(res.Findings) != 0 {
			t.Errorf("block %d: findings %v, want none: the directive names a wait form the gate refuses", i+1, res.Findings)
		}
	}
}

// acceptedWaitBlocks returns the body of each go testwaits-accepted fenced block in text: each is one function body.
func acceptedWaitBlocks(text string) []string {
	var blocks []string
	var body []string
	in := false
	for _, line := range strings.Split(text, "\n") {
		switch strings.TrimSpace(line) {
		case "```go testwaits-accepted":
			in, body = true, nil
		case "```":
			if in {
				blocks, in = append(blocks, strings.Join(body, "\n")), false
			}
		default:
			if in {
				body = append(body, line)
			}
		}
	}
	if in {
		blocks = append(blocks, strings.Join(body, "\n"))
	}
	return blocks
}
