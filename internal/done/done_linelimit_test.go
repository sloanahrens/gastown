package done

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestLineLimitVerdict(t *testing.T) {
	t.Parallel()
	refusal := []string{
		"Change exceeds the 70-added-line constraint: 141 added lines against 70 declared (the refusal is at twice the limit).",
		overLimitLine,
	}
	tests := []struct {
		name   string
		limits []int
		floor  int
		added  int
		refuse bool
		want   []string
	}{
		{"no limit", nil, 0, 500, false, []string{noLimitLine}},
		{"twice the limit passes", []int{70}, 0, 140, false, []string{
			"Change exceeds the 70-added-line constraint: 140 added lines against 70 declared (the refusal is at twice the limit)."}},
		{"past twice refuses", []int{70}, 0, 141, true, refusal},
		{"two numbers read at the larger", []int{45, 60}, 0, 121, true, []string{
			"Change exceeds the 60-added-line constraint: 121 added lines against 60 declared (the bead states 45 and 60; the refusal is at twice the limit).", overLimitLine}},
		{"floor under the declared limit does not move it", []int{150}, 109, 200, false, []string{
			"Change exceeds the 150-added-line constraint: 200 added lines against 150 declared (the refusal is past the town's maximum of 200 added lines)."}},
		{"floor over the declared limit is the limit", []int{40}, 109, 219, true, []string{
			"Change is over the town's maximum of 200 added lines: 219 added lines against 40 declared.", overLimitLine}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if refuse, got := lineLimitVerdict(tc.limits, tc.floor, tc.added, nil); refuse != tc.refuse || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("lineLimitVerdict(%v, %d, %d): refuse %v, lines %q; want refuse %v, lines %q",
					tc.limits, tc.floor, tc.added, refuse, got, tc.refuse, tc.want)
			}
		})
	}
}

// TestOverLimitLineTellsTheSeatToPushFirst: the refusal sends the seat to push,
// check ls-remote and report both shas, the measured count and the limit.
func TestOverLimitLineTellsTheSeatToPushFirst(t *testing.T) {
	t.Parallel()
	err := reportLineLimit(new(bytes.Buffer), new(bytes.Buffer), func() (int, error) { return 141, nil }, "Change: at most 70 added lines in 2 files.", nil, true)
	if err == nil {
		t.Fatal("reportLineLimit accepted 141 added lines against a declared limit of 70")
	}
	_, second, _ := strings.Cut(err.Error(), "\n")
	push, lsRemote := strings.Index(second, "git push origin HEAD:refs/heads/"), strings.Index(second, "git ls-remote origin")
	report := strings.Index(second, "comment both shas, the measured added lines and the limit on the bead")
	if push < 0 || lsRemote < 0 || report < 0 || push > lsRemote || lsRemote > report ||
		!strings.Contains(second, "never --force") || !strings.Contains(second, "check the tip is your HEAD") {
		t.Fatalf("the over-limit line does not push, check ls-remote, then report both shas, the measured count and the limit: %s", second)
	}
}

// TestLineLimitRefusalSaysLockFilesAreNotCounted: the refusal past twice the
// limit tells the seat that lock files are not counted.
func TestLineLimitRefusalSaysLockFilesAreNotCounted(t *testing.T) {
	t.Parallel()
	err := reportLineLimit(new(bytes.Buffer), new(bytes.Buffer), func() (int, error) { return 141, nil }, "Change: at most 70 added lines in 2 files.", nil, true)
	if err == nil {
		t.Fatal("reportLineLimit accepted 141 added lines against a declared limit of 70")
	}
	if !strings.Contains(err.Error(), "Lock files are not counted.") {
		t.Errorf("refusal %q does not say lock files are not counted", err)
	}
}

// TestOverLimitLineWording: the refusal tells a finished seat to report the
// measured count and the limit and stop, and never calls the limit one the bead
// declares, which the band floor can raise.
func TestOverLimitLineWording(t *testing.T) {
	t.Parallel()
	err := reportLineLimit(new(bytes.Buffer), new(bytes.Buffer), func() (int, error) { return 141, nil }, "Change: at most 70 added lines in 2 files.", nil, true)
	if err == nil {
		t.Fatal("reportLineLimit accepted 141 added lines against a declared limit of 70")
	}
	_, second, _ := strings.Cut(err.Error(), "\n")
	tests := []struct {
		name   string
		phrase string
		want   bool
	}{
		{"reports the measured count", "measured added lines", true},
		{"names the limit it reports", "measured added lines and the limit on the bead", true},
		{"never calls the limit one the bead declares", "the limit the bead declares", false},
		{"tells the seat not to propose a split", "Do not propose a split", true},
		{"never says the bead needs a split", "needs a split", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := strings.Contains(second, tc.phrase); got != tc.want {
				t.Errorf("the refusal's second line contains %q = %v, want %v: %s", tc.phrase, got, tc.want, second)
			}
		})
	}
}

// TestLineLimitReportRefusesPolecatOnly: a polecat past twice the declared
// limit is refused on out, a crew branch gets prefixed warnings on errOut and
// no error, and no declared limit means the count is never read.
func TestLineLimitReportRefusesPolecatOnly(t *testing.T) {
	t.Parallel()
	const desc = "Change: at most 70 added lines in 2 files."
	refusal := "Change exceeds the 70-added-line constraint: 141 added lines against 70 declared"
	var polecatOut, polecatErrOut, crewOut, crewErrOut, noLimitOut bytes.Buffer
	countCalled := false
	polecatErr := reportLineLimit(&polecatOut, &polecatErrOut, func() (int, error) { return 141, nil }, desc, nil, true)
	crewErr := reportLineLimit(&crewOut, &crewErrOut, func() (int, error) { return 141, nil }, desc, nil, false)
	noLimitErr := reportLineLimit(&noLimitOut, new(bytes.Buffer), func() (int, error) { countCalled = true; return 0, nil }, "Change: at most 2 files.", nil, false)
	if polecatErr == nil || !strings.Contains(polecatErr.Error(), refusal) || !strings.Contains(polecatErr.Error(), overLimitLine) {
		t.Fatalf("reportLineLimit(polecat) = %v, want the refusal text", polecatErr)
	}
	if !strings.Contains(polecatOut.String(), refusal) || polecatErrOut.Len() != 0 {
		t.Errorf("polecat out %q, errOut %q; want the refusal on out and nothing on errOut", polecatOut.String(), polecatErrOut.String())
	}
	if crewErr != nil || crewOut.Len() != 0 || !strings.Contains(crewErrOut.String(), crewWarningPrefix+refusal) {
		t.Errorf("crew err %v, out %q, errOut %q; want no error, nothing on out and the prefixed warning on errOut", crewErr, crewOut.String(), crewErrOut.String())
	}
	if noLimitErr != nil || countCalled || !strings.Contains(noLimitOut.String(), noLimitLine) {
		t.Errorf("no-limit err %v, count called %v, out %q; want no error, no count and the no-limit line", noLimitErr, countCalled, noLimitOut.String())
	}
}

// TestLineLimitReportCountError: a count that cannot be read is returned
// wrapped as added-line check, never ignored and never printed.
func TestLineLimitReportCountError(t *testing.T) {
	t.Parallel()
	want := errors.New("numstat failed")
	var out, errOut bytes.Buffer
	err := reportLineLimit(&out, &errOut, func() (int, error) { return 0, want }, "Change: at most 70 added lines in 2 files.", nil, false)
	if !errors.Is(err, want) || !strings.HasPrefix(err.Error(), "added-line check: ") {
		t.Errorf("count error = %v, want %q", err, "added-line check: numstat failed")
	}
	if out.Len() != 0 || errOut.Len() != 0 {
		t.Errorf("count error printed out %q, errOut %q; want nothing printed", out.String(), errOut.String())
	}
}

// TestLineLimitReadsTheBandFloor: the check judges at the larger of the bead's
// declared limit and the band median its sp-minutes label reads, so a bead
// declaring 40 passes 198 added lines at sp-minutes:9.5 and is refused at 199,
// while a label that reads no floor leaves the declared limit in charge.
func TestLineLimitReadsTheBandFloor(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		desc   string
		labels []string
		added  int
		refuse bool
	}{
		{"floor binds, at twice", "Change: at most 40 added lines in 2 files.", []string{"sp-minutes:9.5"}, 198, false},
		{"floor binds, past twice", "Change: at most 40 added lines in 2 files.", []string{"sp-minutes:9.5"}, 199, true},
		{"declared binds, at the maximum", "Change: at most 150 added lines in 2 files.", []string{"sp-minutes:9.5"}, 200, false},
		{"declared binds, past twice", "Change: at most 150 added lines in 2 files.", []string{"sp-minutes:9.5"}, 301, true},
		{"no label, at twice", "Change: at most 40 added lines in 2 files.", nil, 80, false},
		{"no label, past twice", "Change: at most 40 added lines in 2 files.", nil, 81, true},
		{"label past the table, past twice", "Change: at most 40 added lines in 2 files.", []string{"sp-minutes:16"}, 81, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out, errOut bytes.Buffer
			err := reportLineLimit(&out, &errOut, func() (int, error) { return tc.added, nil }, tc.desc, tc.labels, true)
			if got := err != nil; got != tc.refuse {
				t.Fatalf("reportLineLimit(%d added lines, labels %v) refused = %v, want %v\nout: %s", tc.added, tc.labels, got, tc.refuse, out.String())
			}
		})
	}
}

// TestLineLimitFloorWording: when the band floor is the larger number the
// over-limit line says so and still names the declared number.
func TestLineLimitFloorWording(t *testing.T) {
	t.Parallel()
	var out, errOut bytes.Buffer
	err := reportLineLimit(&out, &errOut, func() (int, error) { return 199, nil }, "Change: at most 40 added lines in 2 files.", []string{"sp-minutes:9.5"}, true)
	if err == nil {
		t.Fatal("reportLineLimit accepted 199 added lines past twice the 99-line band floor")
	}
	for _, phrase := range []string{
		"Change exceeds the 99-added-line constraint: 199 added lines",
		"against 40 declared",
		"the sp-minutes band floor of 99 is the larger",
	} {
		if !strings.Contains(out.String(), phrase) {
			t.Errorf("the over-limit line lacks %q:\n%s", phrase, out.String())
		}
	}
}

// TestLineLimitSeatVerdict: the seat's check refuses past the smaller of twice
// the larger of declared and floor and the town's maximum, and refuses bad
// input or a count error.
func TestLineLimitSeatVerdict(t *testing.T) {
	t.Parallel()
	countErr := errors.New("numstat failed")
	tests := []struct {
		name                   string
		declared, floor, added int
		countErr               error
		wantCalled, refuse     bool
		wantLine, wantErr      string
	}{
		{"past the limit warns", 70, 0, 71, nil, true, false, "the 70-added-line constraint: 71 added lines", ""},
		{"at twice the limit warns", 70, 0, 140, nil, true, false, "the 70-added-line constraint: 140 added lines", ""},
		{"past twice the limit refuses", 70, 0, 141, nil, true, true, "the 70-added-line constraint: 141 added lines", "the 70-added-line constraint: 141 added lines"},
		{"floor over declared, at the maximum warns", 40, 109, 200, nil, true, false, "the 109-added-line constraint: 200 added lines", ""},
		{"floor over declared, past the maximum refuses", 40, 109, 201, nil, true, true, "Change is over the town's maximum of 200 added lines: 201 added lines against 40 declared", "Change is over the town's maximum of 200 added lines: 201 added lines against 40 declared"},
		{"declared 0 prints no-limit without counting", 0, 109, 500, nil, false, false, noLimitLine, ""},
		{"count error is returned wrapped", 70, 0, 0, countErr, true, false, "", "numstat failed"},
		{"negative declared limit is refused", -70, 0, 0, nil, false, false, "", "declared limit -70"},
		{"negative band floor is refused", 70, -109, 0, nil, false, false, "", "band floor -109"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			called := false
			count := func() (int, error) { called = true; return tc.added, tc.countErr }
			err := SeatLineLimit(&out, count, tc.declared, tc.floor, nil)
			var refusal sizeRefusalError
			if (err == nil) != (tc.wantErr == "") || err != nil && !strings.Contains(err.Error(), tc.wantErr) ||
				tc.countErr != nil && !errors.Is(err, tc.countErr) || tc.refuse && !errors.As(err, &refusal) {
				t.Errorf("err = %v, want an error holding %q", err, tc.wantErr)
			}
			if got := out.String(); (tc.wantLine == "") != (got == "") || !strings.Contains(got, tc.wantLine) {
				t.Errorf("out = %q, want it to hold %q", got, tc.wantLine)
			}
			if called != tc.wantCalled {
				t.Errorf("count called = %v, want %v", called, tc.wantCalled)
			}
		})
	}
}

// TestSeatLineLimitRefusalHoldsOnlyTheMeasuredLine: a file-mode seat past
// twice the limit is told the measured line and never the host path's
// push-and-stop instruction, which does not apply after its push.
func TestSeatLineLimitRefusalHoldsOnlyTheMeasuredLine(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	err := SeatLineLimit(&out, func() (int, error) { return 141, nil }, 70, 0, nil)
	var refusal sizeRefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("SeatLineLimit error = %v, want a sizeRefusalError", err)
	}
	if out.String() != err.Error()+"\n" || !strings.Contains(err.Error(), "141 added lines") {
		t.Errorf("out %q, err %q; want the one measured line", out.String(), err)
	}
	if strings.Contains(out.String(), overLimitLine) || strings.Contains(err.Error(), overLimitLine) {
		t.Errorf("refusal %q holds the host path's push-and-stop instruction", err)
	}
}

// TestLineLimitMaximum: a first pass is refused past 200 added lines whatever
// its declared limit, and a rework only past 400 unless size-ok, on the bead
// path and the file-mode seat path alike; a crew branch is only warned.
func TestLineLimitMaximum(t *testing.T) {
	t.Parallel()
	const reworkRule = "(a rework is refused past 400 added lines)."
	tests := []struct {
		name      string
		declared  int
		added     int
		labels    []string
		crew      bool
		refuse    bool
		wantPrint string
	}{
		{"first pass at the maximum passes", 150, 200, nil, false, false, "the 150-added-line constraint: 200 added lines"},
		{"first pass past the maximum refuses", 150, 201, nil, false, true, "Change is over the town's maximum of 200 added lines: 201 added lines against 150 declared."},
		{"declared 300 refuses 250", 300, 250, nil, false, true, "Change is over the town's maximum of 200 added lines: 250 added lines against 300 declared."},
		{"rework passes 300", 110, 300, []string{"rework"}, false, false, reworkRule},
		{"rework adding no lines passes", 110, 0, []string{"rework"}, false, false, ""},
		{"rework passes 400", 110, 400, []string{"rework"}, false, false, reworkRule},
		{"rework refuses 401", 110, 401, []string{"rework"}, false, true, reworkRule},
		{"size-ok rework passes 450", 110, 450, []string{"rework", "size-ok"}, false, false, reworkRule},
		{"crew branch is warned at 250", 150, 250, nil, true, false, "Change is over the town's maximum of 200 added lines: 250 added lines against 150 declared."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, seat := range []bool{false, true} {
				if tc.crew && seat {
					continue
				}
				var out, errOut bytes.Buffer
				count := func() (int, error) { return tc.added, nil }
				var err error
				if seat {
					err = SeatLineLimit(&out, count, tc.declared, 0, tc.labels)
				} else {
					err = reportLineLimit(&out, &errOut, count, fmt.Sprintf("Change: at most %d added lines in 2 files.", tc.declared), tc.labels, !tc.crew)
				}
				printed := out.String()
				if tc.crew {
					printed = errOut.String()
				}
				if (err != nil) != tc.refuse || !strings.Contains(printed, tc.wantPrint) {
					t.Errorf("seat %v: err = %v, printed %q; want refuse %v holding %q", seat, err, printed, tc.refuse, tc.wantPrint)
				}
			}
		})
	}
}
