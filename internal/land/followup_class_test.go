package land

import (
	"slices"
	"strings"
	"testing"
)

func TestFollowupNoted(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		f    Finding
		want bool
	}{
		{"a comment anywhere", Finding{Title: "a comment", Path: "internal/land/x.go", Class: FindingClassComment}, true},
		{"test style anywhere", Finding{Title: "a test style", Path: "internal/land/x_test.go", Class: FindingClassTestStyle}, true},
		{"behaviour in code", Finding{Title: "a behaviour", Path: "internal/land/x.go", Class: FindingClassBehaviour}, false},
		{"behaviour under docs", Finding{Title: "a behaviour", Path: "docs/x.md", Class: FindingClassBehaviour}, false},
		{"behaviour under directives", Finding{Title: "a behaviour", Path: "directives/x.md", Class: FindingClassBehaviour}, false},
		{"design under docs", Finding{Title: "a design", Path: "docs/x.md", Class: FindingClassDesign}, true},
		{"design under directives", Finding{Title: "a design", Path: "directives/x.md", Class: FindingClassDesign}, true},
		{"empty class under docs", Finding{Title: "an old finding", Path: "docs/x.md"}, true},
		{"empty class under directives", Finding{Title: "an old finding", Path: "directives/x.md"}, true},
		{"missing test under docs", Finding{Title: "a missing test", Path: "docs/x.md", Class: FindingClassMissingTest}, true},
		{"process under directives", Finding{Title: "a process", Path: "directives/x.md", Class: FindingClassProcess}, true},
		{"design in code", Finding{Title: "a design", Path: "internal/land/x.go", Class: FindingClassDesign}, false},
		{"empty class in code", Finding{Title: "an old finding", Path: "internal/land/x.go"}, false},
		{"a look-alike prefix", Finding{Title: "a design", Path: "docsite/x.md", Class: FindingClassDesign}, false},
		{"a docs dir below the root", Finding{Title: "a design", Path: "internal/docs/x.md", Class: FindingClassDesign}, false},
		{"a cleaned docs path", Finding{Title: "a design", Path: "./docs/x.md", Class: FindingClassDesign}, true},
		{"the docs directory itself", Finding{Title: "a design", Path: "docs", Class: FindingClassDesign}, true},
		{"no path", Finding{Title: "a design", Class: FindingClassDesign}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := followupNoted(c.f); got != c.want {
				t.Errorf("followupNoted(%+v) = %v, want %v", c.f, got, c.want)
			}
		})
	}
}

func TestSplitNoted(t *testing.T) {
	t.Parallel()
	filed, noted := splitNoted([]Finding{
		{Title: "a behaviour", Path: "internal/land/x.go", Class: FindingClassBehaviour},
		{Title: "a comment", Path: "internal/land/x.go", Class: FindingClassComment},
		{Title: "a design", Path: "internal/land/x.go", Class: FindingClassDesign},
		{Title: "a test style", Path: "internal/land/x_test.go", Class: FindingClassTestStyle},
		{Title: "a docs test style", Path: "docs/x.md", Class: FindingClassTestStyle},
		{Title: "a missing test", Path: "internal/land/x.go", Class: FindingClassMissingTest},
		{Title: "a process", Path: "internal/land/x.go", Class: FindingClassProcess},
		{Title: "an old finding", Path: "internal/land/x.go", Class: ""},
		{Title: "docs design", Path: "docs/x.md", Class: FindingClassDesign},
		{Title: "directive design", Path: "directives/x.md", Class: FindingClassDesign},
		{Title: "docs behaviour", Path: "docs/x.md", Class: FindingClassBehaviour},
		{Title: "a docs comment", Path: "docs/x.md", Class: FindingClassComment},
	})
	if got, want := findingTitles(noted), []string{"a comment", "a test style", "a docs test style", "docs design", "directive design", "a docs comment"}; !slices.Equal(got, want) {
		t.Errorf("noted = %v, want %v", got, want)
	}
	if got, want := findingTitles(filed), []string{"a behaviour", "a design", "a missing test", "a process", "an old finding", "docs behaviour"}; !slices.Equal(got, want) {
		t.Errorf("filed = %v, want %v", got, want)
	}
}

func findingTitles(findings []Finding) []string {
	titles := make([]string, len(findings))
	for i, f := range findings {
		titles[i] = f.Title
	}
	return titles
}

// TestFollowupNoteComment: the note names the first followupNoteLineLimit
// findings and counts the rest, so exactly that many findings carry no overflow
// line and one more carries "and 1 more", the count a rest > 1 bound would drop
// (gt-g3b9a5).
func TestFollowupNoteComment(t *testing.T) {
	t.Parallel()
	const header = "minor notes om raised on gt-abc (approved at 0.82, landed 01234567), filed as no bead:"
	cases := []struct {
		name      string
		noted     []Finding
		wantLines int    // finding lines the note names
		overflow  string // the "and N more" line, "" when there is none
	}{
		{"exactly the line limit", numberedFindings(followupNoteLineLimit), followupNoteLineLimit, ""},
		{"one past the line limit", numberedFindings(followupNoteLineLimit + 1), followupNoteLineLimit, "and 1 more"},
		{"five past the line limit", numberedFindings(followupNoteLineLimit + 5), followupNoteLineLimit, "and 5 more"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := followupNoteComment(Work{BeadID: "gt-abc"}, Result{
				LandedCommit: "0123456789abcdef",
				Verdict:      Verdict{Score: 0.82},
			}, c.noted)
			if !strings.HasPrefix(got, header+"\n") {
				t.Fatalf("note = %q, want it to open with %q", got, header)
			}
			if n := strings.Count(got, "\n- "); n != c.wantLines {
				t.Errorf("note names %d findings, want %d:\n%s", n, c.wantLines, got)
			}
			if !strings.Contains(got, "\n- finding 20 (internal/land/note.go:20, behaviour)") {
				t.Errorf("note does not name finding 20:\n%s", got)
			}
			if strings.Contains(got, "finding 21") {
				t.Errorf("note names a finding past the line limit:\n%s", got)
			}
			if c.overflow == "" {
				if strings.Contains(got, "\nand ") {
					t.Errorf("note counts an overflow when every finding fits:\n%s", got)
				}
			} else if !strings.HasSuffix(got, "\n"+c.overflow) {
				t.Errorf("note = %q, want it to end with %q", got, c.overflow)
			}
		})
	}
}
