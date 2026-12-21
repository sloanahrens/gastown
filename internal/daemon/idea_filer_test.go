package daemon

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

// fakeIdeaFiler records the calls fileIdeas makes as [title, description]. listErr
// fails filedLinks; fileErr fails file for the idea titled failTitle.
type fakeIdeaFiler struct {
	filed     map[string]bool
	listErr   error
	failTitle string
	fileErr   error
	listed    bool
	created   [][2]string
	nextID    int
}

func (f *fakeIdeaFiler) filedLinks(context.Context) (map[string]bool, error) {
	f.listed = true
	return f.filed, f.listErr
}

func (f *fakeIdeaFiler) file(_ context.Context, title, description string) (string, error) {
	f.created = append(f.created, [2]string{title, description})
	if f.fileErr != nil && title == f.failTitle {
		return "", f.fileErr
	}
	f.nextID++
	return fmt.Sprintf("hq-new-%d", f.nextID), nil
}

func TestFileIdeas(t *testing.T) {
	t.Parallel()
	const week = "2026-W52"
	boom := errors.New("bd create failed")
	alpha := peopleeater.WeeklyIdeaText{Title: "Alpha", Link: "https://example.test/a"}
	beta := peopleeater.WeeklyIdeaText{Title: "Beta", Link: "https://example.test/b"}
	old := peopleeater.WeeklyIdeaText{Title: "Old", Link: " https://example.test/old "}
	// text is the call fileIdeas must make for idea i: the text IdeaBeadText returns.
	text := func(i peopleeater.WeeklyIdeaText) [2]string {
		title, description := peopleeater.IdeaBeadText(week, i)
		return [2]string{title, description}
	}
	tests := []struct {
		name          string
		filer         *fakeIdeaFiler
		ideas         []peopleeater.WeeklyIdeaText
		wantIDs       []string
		wantCalls     [][2]string
		wantList      bool
		wantErrIs     error
		wantErrPrefix string
	}{
		{name: "files new ideas in order and skips filed and repeated links",
			filer:     &fakeIdeaFiler{filed: map[string]bool{"https://example.test/old": true}},
			ideas:     []peopleeater.WeeklyIdeaText{alpha, old, beta, alpha},
			wantIDs:   []string{"hq-new-1", "hq-new-2"},
			wantCalls: [][2]string{text(alpha), text(beta)},
			wantList:  true},
		{name: "no ideas returns nil without listing or filing", filer: &fakeIdeaFiler{}},
		{name: "a failed list files nothing",
			filer:         &fakeIdeaFiler{listErr: boom},
			ideas:         []peopleeater.WeeklyIdeaText{alpha},
			wantList:      true,
			wantErrIs:     boom,
			wantErrPrefix: "idea_filer: list filed ideas:"},
		{name: "a failed file keeps the next idea and names its link",
			filer:         &fakeIdeaFiler{failTitle: text(alpha)[0], fileErr: boom},
			ideas:         []peopleeater.WeeklyIdeaText{alpha, beta},
			wantIDs:       []string{"hq-new-1"},
			wantCalls:     [][2]string{text(alpha), text(beta)},
			wantList:      true,
			wantErrIs:     boom,
			wantErrPrefix: `idea_filer: file "https://example.test/a":`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ids, err := fileIdeas(context.Background(), tc.filer, week, tc.ideas)
			if !reflect.DeepEqual(ids, tc.wantIDs) {
				t.Errorf("fileIdeas ids = %q; want %q", ids, tc.wantIDs)
			}
			if !reflect.DeepEqual(tc.filer.created, tc.wantCalls) {
				t.Errorf("file calls = %q; want %q", tc.filer.created, tc.wantCalls)
			}
			if tc.filer.listed != tc.wantList {
				t.Errorf("filedLinks called = %t; want %t", tc.filer.listed, tc.wantList)
			}
			if (err == nil) != (tc.wantErrIs == nil) || (err != nil && !errors.Is(err, tc.wantErrIs)) {
				t.Fatalf("fileIdeas error = %v; want one wrapping %v", err, tc.wantErrIs)
			}
			if err != nil && !strings.HasPrefix(err.Error(), tc.wantErrPrefix) {
				t.Errorf("fileIdeas error = %q; want prefix %q", err, tc.wantErrPrefix)
			}
		})
	}
}
