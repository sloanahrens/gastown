package presubmit

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

// TestLandedEvents holds one row per rule for each selected test's outcome in a
// go test -json stream; an unreadable stream is an error with every test FAIL (gt-ru4pkn).
func TestLandedEvents(t *testing.T) {
	t.Parallel()
	const dir = "internal/presubmit"
	pass := `{"Action":"pass","Test":"TestA"}`
	closed := errors.New("closed")
	tests := []struct {
		name     string
		stream   io.Reader
		selected []string
		want     []LandedOutcome
		wantErr  bool
	}{
		{"pass, fail, skip and no event each get their outcome in selected order", strings.NewReader(pass + "\n" + `{"Action":"fail","Test":"TestB"}` + "\n" + `{"Action":"skip","Test":"TestC"}`),
			[]string{"TestC", "TestD", "TestB", "TestA"}, []LandedOutcome{{"SKIP", dir, "TestC"}, {"FAIL", dir, "TestD"}, {"FAIL", dir, "TestB"}, {"PASS", dir, "TestA"}}, false},
		{"a subtest fail changes no parent pass", strings.NewReader(pass + "\n" + `{"Action":"fail","Test":"TestA/sub"}`),
			[]string{"TestA"}, []LandedOutcome{{"PASS", dir, "TestA"}}, false},
		{"a selected subtest with a pass event is no result", strings.NewReader(`{"Action":"pass","Test":"TestA/sub"}`),
			[]string{"TestA/sub"}, []LandedOutcome{{"FAIL", dir, "TestA/sub"}}, false},
		{"a pass after a fail for the same test is still FAIL", strings.NewReader(`{"Action":"fail","Test":"TestA"}` + "\n" + pass),
			[]string{"TestA"}, []LandedOutcome{{"FAIL", dir, "TestA"}}, false},
		{"a non-JSON line changes nothing", strings.NewReader("ok  \tp\t0.1s\n" + pass),
			[]string{"TestA"}, []LandedOutcome{{"PASS", dir, "TestA"}}, false},
		{"an unreadable stream is an error with every selected test FAIL", iotest.ErrReader(closed),
			[]string{"TestA", "TestB"}, []LandedOutcome{{"FAIL", dir, "TestA"}, {"FAIL", dir, "TestB"}}, true},
		{"a read that fails after a pass is an error and discards the pass", io.MultiReader(strings.NewReader(pass), iotest.ErrReader(closed)),
			[]string{"TestA"}, []LandedOutcome{{"FAIL", dir, "TestA"}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := LandedEvents(tt.stream, dir, tt.selected)
			if (err != nil) != tt.wantErr {
				t.Fatalf("LandedEvents error = %v, want error %v", err, tt.wantErr)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("LandedEvents = %+v, want %+v", got, tt.want)
			}
		})
	}
}
