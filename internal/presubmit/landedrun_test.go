package presubmit

import (
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
)

// landedRunTestWriter records its writes in b and fails its nth one; a zero n never fails.
type landedRunTestWriter struct {
	b   strings.Builder
	n   int
	err error
}

func (w *landedRunTestWriter) Write(p []byte) (int, error) {
	w.n--
	if w.n == 0 {
		return 0, w.err
	}
	return w.b.Write(p)
}

// TestRunLandedIntegration holds one row per rule of the landed run: the base and packages reach their seams,
// output prints before outcome lines, any FAIL or read, go test or write error is 1, and nothing selected runs no go.
func TestRunLandedIntegration(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	run := []string{"test", "-json", "-tags", "integration", "-count=1", "-run", "^(TestA|TestB)$", "./pkg"}
	passA, passB := `{"Action":"pass","Test":"TestA"}`, `{"Action":"pass","Test":"TestB"}`
	skipB, failB := `{"Action":"skip","Test":"TestB"}`, `{"Action":"fail","Test":"TestB"}`
	outA := `{"Action":"output","Test":"TestA","Output":"ok line\n"}`
	buildOut := `{"Action":"output","Test":"TestA","Output":"x_test.go:3: undefined\n"}`
	const notRun, passLines = "not run: x_test.go\n", "landed-test: PASS pkg TestA\nlanded-test: PASS pkg TestB\n"
	const failLines = "landed-test: FAIL pkg TestA\nlanded-test: FAIL pkg TestB\n"
	tests := []struct {
		name       string
		args       []string
		noPackages bool
		listErr    error
		stream     string
		goErr      error
		outputErr  error
		eventsErr  error
		failNth    int
		want       int
		wantBase   string
		wantRun    bool
		wantOut    string
		wantStderr string
	}{
		{name: "each selected test prints its line and pass and skip alone leave 0", stream: passA + "\n" + skipB + "\n", wantBase: "HEAD^1", wantRun: true, wantOut: notRun + "landed-test: PASS pkg TestA\nlanded-test: SKIP pkg TestB\n"},
		{name: "a given base reaches list", args: []string{"-base", "main"}, stream: passA + "\n" + passB, wantBase: "main", wantRun: true, wantOut: notRun + passLines},
		{name: "a passing run prints the package output before its outcome lines", stream: outA + "\n" + passA + "\n" + passB, wantBase: "HEAD^1", wantRun: true, wantOut: notRun + "  | ok line\n" + passLines},
		{name: "a FAIL outcome is 1 although go test returned no error", stream: passA + "\n" + failB, want: 1, wantBase: "HEAD^1", wantRun: true, wantOut: notRun + "landed-test: PASS pkg TestA\nlanded-test: FAIL pkg TestB\n", wantStderr: "a selected test FAIL"},
		{name: "a go test error with every test passed is 1", stream: passA + "\n" + passB, goErr: boom, want: 1, wantBase: "HEAD^1", wantRun: true, wantOut: notRun + passLines, wantStderr: "pkg failed: boom\n"},
		{name: "a go test error with an empty stream prints one line naming the package and a FAIL per test", goErr: boom, want: 1, wantBase: "HEAD^1", wantRun: true, wantOut: notRun + "landed: go test wrote no output for pkg\n" + failLines, wantStderr: "pkg failed: boom\n"},
		{name: "a build failure prints its captured text and a FAIL per test", stream: buildOut, goErr: boom, want: 1, wantBase: "HEAD^1", wantRun: true, wantOut: notRun + "  | x_test.go:3: undefined\n" + failLines},
		{name: "an output error is 1", stream: passA + "\n" + passB, outputErr: boom, want: 1, wantBase: "HEAD^1", wantRun: true, wantOut: notRun + passLines, wantStderr: "boom"},
		{name: "an events error is 1", stream: passA, eventsErr: boom, want: 1, wantBase: "HEAD^1", wantRun: true, wantOut: notRun, wantStderr: "pkg failed: boom\n"},
		{name: "an outcome line that cannot be written is 1", stream: passA + "\n" + passB, failNth: 2, want: 1, wantBase: "HEAD^1", wantRun: true, wantOut: notRun + "landed-test: PASS pkg TestB\n", wantStderr: "boom"},
		{name: "a package output that cannot be written is 1", stream: outA + "\n" + passA + "\n" + passB, failNth: 2, want: 1, wantBase: "HEAD^1", wantRun: true, wantOut: notRun + passLines, wantStderr: "boom"},
		{name: "no package selected runs no go and says so", noPackages: true, wantBase: "HEAD^1", wantOut: "no integration test changed\n"},
		{name: "a list error is 1, printed, and runs no go", listErr: boom, want: 1, wantBase: "HEAD^1", wantStderr: "landed: boom\n"},
		{name: "an empty base is 2 and calls nothing", args: []string{"-base", ""}, want: 2, wantStderr: "-base must not be empty"},
		{name: "an unknown flag is 2 and calls nothing", args: []string{"-nope"}, want: 2, wantStderr: "not defined"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var gotBase string
			var lists int
			var calls [][]string
			out := &landedRunTestWriter{n: tt.failNth, err: boom}
			var errOut strings.Builder
			list := func(base string) ([]RedBasePackage, []string, error) {
				lists++
				gotBase = base
				if tt.noPackages {
					return nil, nil, nil
				}
				// Packages come back with the error, so ignoring it would run them.
				return []RedBasePackage{{Dir: "pkg", Tests: []RedBaseTest{{Name: "TestA"}, {Name: "TestB"}}}}, []string{"x_test.go"}, tt.listErr
			}
			goTest := func(args []string, w io.Writer) error {
				calls = append(calls, args)
				fmt.Fprint(w, tt.stream)
				return tt.goErr
			}
			output, events := LandedOutput, LandedEvents
			if tt.outputErr != nil {
				output = func(io.Reader) (string, error) { return "", tt.outputErr }
			}
			if tt.eventsErr != nil {
				events = func(io.Reader, string, []string) ([]LandedOutcome, error) { return nil, tt.eventsErr }
			}
			got := runLandedRun(tt.args, out, &errOut, list, goTest, output, events)
			if got != tt.want {
				t.Errorf("exit = %d, want %d", got, tt.want)
			}
			if tt.wantBase != "" && (lists != 1 || gotBase != tt.wantBase) {
				t.Errorf("list calls = %d, base %q; want 1, base %q", lists, gotBase, tt.wantBase)
			}
			var wantCalls [][]string
			if tt.wantRun {
				wantCalls = [][]string{run}
			}
			if !reflect.DeepEqual(calls, wantCalls) || out.b.String() != tt.wantOut {
				t.Errorf("go test calls %q, stdout %q; want %q, %q", calls, out.b.String(), wantCalls, tt.wantOut)
			}
			if !strings.Contains(errOut.String(), tt.wantStderr) {
				t.Errorf("stderr = %q, want one containing %q", errOut.String(), tt.wantStderr)
			}
		})
	}
}

// TestLandedRunTestUnselected holds the row for a go test naming a package the run did not select: the seam
// errors naming it and runs no go test or write.
func TestLandedRunTestUnselected(t *testing.T) {
	t.Parallel()
	var called bool
	goTest := func([]string, io.Writer) error { called = true; return nil }
	seam := landedOutcomes([]RedBasePackage{{Dir: "pkg", Tests: []RedBaseTest{{Name: "TestA"}}}}, goTest, LandedOutput, LandedEvents)
	var w strings.Builder
	err := seam([]string{"test", "-json", "-tags", "integration", "-count=1", "-run", "^(TestX)$", "./other"}, &w)
	if err == nil || !strings.Contains(err.Error(), "./other") || called || w.Len() != 0 {
		t.Errorf("error = %v, go test called %t, stdout %q; want an error naming ./other and nothing run", err, called, w.String())
	}
}
