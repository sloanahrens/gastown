package daemon

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

var errWeeklyDown, errFileDown = errors.New("weekly down"), errors.New("file down")

// ideaStep is one call: the week reported, the errors returned, and what the call must do.
type ideaStep struct {
	week, set, errPre string
	weekErr, fileErr  error
	errIs             error
	files             bool
}

func tryReport(week string) peopleeater.Weekly {
	idea := peopleeater.WeeklyIdea{Idea: peopleeater.WeeklyIdeaText{Title: week, Link: week}, Sheet: &peopleeater.WeeklySheet{Lean: "try"}}
	return peopleeater.Weekly{Scores: peopleeater.WeeklyScores{Week: week, Ideas: []peopleeater.WeeklyIdea{idea}}}
}

func TestFileWeeklyIdeas(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name  string
		filed string
		steps []ideaStep
	}{
		{"unfiled week files once, repeat only fetches", "", []ideaStep{{week: "W51", files: true, set: "W51"}, {week: "W51", set: "W51"}}},
		{"new week files again, empty week files nothing", "W50", []ideaStep{{week: "W51", files: true, set: "W51"}, {set: "W51"}, {week: "W52", files: true, set: "W52"}}},
		{"failures are wrapped, failed file retries", "W50", []ideaStep{
			{weekErr: errWeeklyDown, errPre: "people_eater: weekly:", errIs: errWeeklyDown, set: "W50"},
			{week: "W51", fileErr: errFileDown, files: true, errPre: "people_eater: file ideas:", errIs: errFileDown, set: "W50"},
			{week: "W51", files: true, set: "W51"},
		}},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var cur ideaStep
			var weekly, files int
			s := ideaSeams{
				weekly: func(context.Context, string) (peopleeater.Weekly, error) {
					weekly++
					return tryReport(cur.week), cur.weekErr
				},
				file: func(_ context.Context, week string, ideas []peopleeater.WeeklyIdeaText) ([]string, error) {
					files++
					if want := peopleeater.TryIdeas(tryReport(cur.week)); week != cur.week || !reflect.DeepEqual(ideas, want) {
						t.Errorf("file(%q, %+v); want week %q and ideas %+v", week, ideas, cur.week, want)
					}
					return nil, cur.fileErr
				},
			}
			st := &ideaState{filedWeek: tc.filed}
			for i, step := range tc.steps {
				cur = step
				before := files
				err := fileWeeklyIdeas(context.Background(), st, s, "token")
				if weekly != i+1 || (files > before) != step.files {
					t.Fatalf("step %d: weekly calls = %d, file called = %t; want %d and %t", i, weekly, files > before, i+1, step.files)
				}
				if step.errPre == "" && err != nil || step.errPre != "" && (err == nil || !strings.HasPrefix(err.Error(), step.errPre) || !errors.Is(err, step.errIs)) {
					t.Fatalf("step %d: err = %v; want one starting %q wrapping %v", i, err, step.errPre, step.errIs)
				}
				if st.filedWeek != step.set {
					t.Fatalf("step %d: filedWeek = %q; want %q", i, st.filedWeek, step.set)
				}
			}
		})
	}
}
