package land

import (
	"reflect"
	"strings"
	"testing"
)

// TestFollowupSkipsKeep: followupSkips keeps, for each finding the skip hook
// dropped, the audit entry the skips line will carry: the class FollowupClass names,
// the file, the hook's reason and the fingerprint, never the title or the claim, in
// the order skipped. A finding read twice is kept once and asks the class function
// once, a nil class function gives the empty class, and a class function that
// panics gives the empty class, the finding is still recorded and the panic is the
// one failure line of the landing (gt-xwdiiy). The first panic of a landing is
// that line whatever panics later, so a landing whose hook and class function both
// panic names only the first (gt-2hcbm8).
func TestFollowupSkipsKeep(t *testing.T) {
	t.Parallel()
	w := Work{BeadID: "gt-abc", Rig: "gastown"}
	findings := followupCandidates([]Finding{
		minorAt("internal/land/note.go", 230, "wording nit"),
		minorAt("internal/land/hook.go", 12, "protected path"),
		minorAt("internal/land/keep.go", 3, "keep me"),
	})
	hook := func(_ Work, c FollowupCandidate) string {
		switch c.Title {
		case "wording nit":
			return "doc-nit"
		case "protected path":
			return "protected-path"
		}
		return ""
	}
	entry := func(c FollowupCandidate, class, reason string) FollowupSkipped {
		return FollowupSkipped{Class: class, File: c.Path, Reason: reason, Fingerprint: Fingerprint(c.Path, c.Title)}
	}
	named := func(c FollowupCandidate) string { return "class-of-" + c.Title }
	for _, tc := range []struct {
		name        string
		class       func(FollowupCandidate) string
		reads       int
		want        []FollowupSkipped
		wantCalls   int
		wantFailure string
	}{
		{"two skipped findings are kept in order", named, 1,
			[]FollowupSkipped{entry(findings[0], "class-of-wording nit", "doc-nit"), entry(findings[1], "class-of-protected path", "protected-path")}, 2, ""},
		{"read twice: kept once, the class asked once", named, 2,
			[]FollowupSkipped{entry(findings[0], "class-of-wording nit", "doc-nit"), entry(findings[1], "class-of-protected path", "protected-path")}, 2, ""},
		{"no class function: the empty class", nil, 1,
			[]FollowupSkipped{entry(findings[0], "", "doc-nit"), entry(findings[1], "", "protected-path")}, 0, ""},
		{"a class function that panics: the empty class, still recorded", func(FollowupCandidate) string { panic("class table is gone") }, 1,
			[]FollowupSkipped{entry(findings[0], "", "doc-nit"), entry(findings[1], "", "protected-path")}, 2, "the follow-up class function failed (class table is gone); recording the empty class"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			l := &Lander{FollowupSkip: hook}
			if tc.class != nil {
				l.FollowupClass = func(c FollowupCandidate) string {
					calls++
					return tc.class(c)
				}
			}
			skips := newFollowupSkips()
			var kept []FollowupCandidate
			for i := 0; i < tc.reads; i++ {
				kept = l.skippedCandidates(w, findings, skips)
			}
			if len(kept) != 1 || kept[0].Title != "keep me" {
				t.Errorf("kept %v, want only the finding the hook did not skip", kept)
			}
			if got := skips.skipped(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("skipped() = %+v, want %+v", got, tc.want)
			}
			if tc.class != nil && calls != tc.wantCalls {
				t.Errorf("the class function was called %d times, want %d (once per skipped finding)", calls, tc.wantCalls)
			}
			if !strings.Contains(skips.failure, tc.wantFailure) || (tc.wantFailure == "") != (skips.failure == "") {
				t.Errorf("failure = %q, want %q", skips.failure, tc.wantFailure)
			}
		})
	}
	// The first panic of a landing is the one line that reports it, whether the
	// hook or the class function raised it first and whatever panics later. Each
	// row below runs a whole landing and reads the log: only the first panic's
	// text may appear, and exactly once (gt-2hcbm8).
	firstPanicHook := func(_ Work, c FollowupCandidate) string {
		if c.Title == "policy panic" {
			panic("policy gone")
		}
		return "doc-nit"
	}
	panicClass := func(FollowupCandidate) string { panic("class table gone") }
	for _, tc := range []struct {
		name     string
		findings []Finding
		skip     func(Work, FollowupCandidate) string
		class    func(FollowupCandidate) string
		named    string
		notNamed string
	}{
		{
			name: "the hook panics first, the class function later",
			findings: []Finding{
				minorAt("internal/land/hook.go", 12, "policy panic"),
				minorAt("internal/land/note.go", 230, "a doc nit"),
			},
			skip: firstPanicHook, class: panicClass,
			named: "policy gone", notNamed: "class table gone",
		},
		{
			name: "the class function panics first, the hook later",
			findings: []Finding{
				minorAt("internal/land/note.go", 230, "a doc nit"),
				minorAt("internal/land/hook.go", 12, "policy panic"),
			},
			skip: firstPanicHook, class: panicClass,
			named: "class table gone", notNamed: "policy gone",
		},
		{
			name: "the hook panics twice, and the first panic is named",
			findings: []Finding{
				minorAt("internal/land/hook.go", 12, "first panic"),
				minorAt("internal/land/hook.go", 24, "second panic"),
			},
			skip: func(_ Work, c FollowupCandidate) string {
				switch c.Title {
				case "first panic":
					panic("policy gone (first)")
				case "second panic":
					panic("policy gone (second)")
				}
				return ""
			},
			named: "policy gone (first)", notNamed: "policy gone (second)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFollowupFixture(t, 0.8, tc.findings)
			f.lander.FollowupSkip = tc.skip
			f.lander.FollowupClass = tc.class
			log := f.run()
			if n := strings.Count(log, tc.named); n != 1 {
				t.Errorf("the log names the first panic %q %d times, want once:\n%s", tc.named, n, log)
			}
			if strings.Contains(log, tc.notNamed) {
				t.Errorf("the log names the later panic %q, want only the first:\n%s", tc.notNamed, log)
			}
		})
	}
}
