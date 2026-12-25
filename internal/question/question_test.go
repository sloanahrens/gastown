package question

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
)

func TestQuestionHeldIDs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
		want []string
	}{
		{"prose line keeps its ids", "gt-wisp-590yk, hq-cv-abc and nothing else", []string{"gt-wisp-590yk", "hq-cv-abc"}},
		{"bullet takes the leading id only", "- gt-abc (the follow-up to gt-xyz; needs a re-run)", []string{"gt-abc"}},
		{"one id per bullet, annotations dropped", "- gt-abc e-stop pending\n- hq-cv-def: a follow-up\n- gt-wisp-590yk", []string{"gt-abc", "hq-cv-def", "gt-wisp-590yk"}},
		{"stub line names no bead", "- stub: re-run once the follow-up lands", nil},
		{"none line names no bead", "- none", nil},
		{"bare none and blank lines", "none\n\n  \n", nil},
		{"dotted id", "- gt-3t8.1 (re-run)", []string{"gt-3t8.1"}},
		{"empty bullet", "-\n- ", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := HeldIDs(tc.body); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("HeldIDs(%q) = %v, want %v", tc.body, got, tc.want)
			}
		})
	}
}

// A question is answered when the operator's reply comes after the newest
// overseer note: a person's comment without the prefix, or the answered_at
// record gt answer sets. An agent's comment counts for nothing.
func TestQuestionAnsweredReadsTheNewestComment(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	when := func(min int) string { return at.Add(time.Duration(min) * time.Minute).Format(time.RFC3339) }
	c := func(text string, min int) beads.Comment {
		return beads.Comment{Author: "the-operator", Text: text, CreatedAt: when(min)}
	}
	a := func(text string, min int) beads.Comment {
		return beads.Comment{Author: "town/crew/bird", Text: text, CreatedAt: when(min)}
	}
	rec := func(min int) *beads.Issue {
		return &beads.Issue{Metadata: json.RawMessage(`{"answered_at":"` + when(min) + `"}`)}
	}
	cases := []struct {
		name     string
		issue    *beads.Issue
		comments []beads.Comment
		want     bool
	}{
		{"no comment", nil, nil, false},
		{"overseer note only", nil, []beads.Comment{c("[overseer] asked", 0)}, false},
		{"the operator after the overseer", nil, []beads.Comment{c("[overseer] asked", 0), c("yes", 5)}, true},
		{"overseer after the operator", nil, []beads.Comment{c("[overseer] asked", 0), c("yes", 5), c("[overseer] on it", 9)}, false},
		{"listed out of order, newest by time wins", nil, []beads.Comment{c("yes", 5), c("[overseer] asked", 0)}, true},
		{"a reply in the same second as the note does not count", nil, []beads.Comment{c("yes", 5), c("[overseer] on it", 5)}, false},
		{"a record in the same second as the note does not count", rec(5), []beads.Comment{a("yes", 5), c("[overseer] on it", 5)}, false},
		{"a reply whose time does not parse, with no note", nil, []beads.Comment{{Author: "the-operator", Text: "yes"}}, true},
		{"a reply whose time does not parse after an overseer note", nil, []beads.Comment{c("[overseer] asked", 0), {Author: "the-operator", Text: "yes"}}, false},
		{"a crew bird's comment on an open question", nil, []beads.Comment{a("yes", 5)}, false},
		{"a crew bird's comment after the overseer", nil, []beads.Comment{c("[overseer] asked", 0), a("yes", 5)}, false},
		{"a person's reply stays counted after a crew bird's", nil, []beads.Comment{c("[overseer] asked", 0), c("yes", 5), a("noted", 9)}, true},
		{"an unnamed author's reply", nil, []beads.Comment{c("[overseer] asked", 0), {Text: "yes", CreatedAt: when(5)}}, false},
		{"the daemon's reply", nil, []beads.Comment{c("[overseer] asked", 0), {Author: "daemon", Text: "yes", CreatedAt: when(5)}}, false},
		{"the overseer's gt answer: record and agent comment", rec(5), []beads.Comment{a("yes", 5)}, true},
		{"a newer overseer note clears the gt answer", rec(5), []beads.Comment{a("yes", 5), c("[overseer] on it", 9)}, false},
		{"a record before the overseer's note", rec(-1), []beads.Comment{c("[overseer] asked", 0), a("yes", 5)}, false},
		{"a record beside a non-string key", &beads.Issue{Metadata: json.RawMessage(`{"holder":{"slot":1},"answered_at":"` + when(5) + `"}`)}, []beads.Comment{a("yes", 5)}, true},
		{"an unreadable record", &beads.Issue{Metadata: json.RawMessage(`{"answered_at":"soon"}`)}, []beads.Comment{a("yes", 5)}, false},
	}
	for _, tc := range cases {
		if got := Answered(tc.issue, tc.comments); got != tc.want {
			t.Errorf("%s: Answered = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// OperatorReplied is the reply check Answered makes, with the note's time and
// whether there is a note passed in so a caller with no note asks the same
// question.
func TestOperatorReplied(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	when := func(min int) string { return at.Add(time.Duration(min) * time.Minute).Format(time.RFC3339) }
	c := func(author, text string, min int) beads.Comment {
		return beads.Comment{Author: author, Text: text, CreatedAt: when(min)}
	}
	rec := func(min int) *beads.Issue {
		return &beads.Issue{Metadata: json.RawMessage(`{"answered_at":"` + when(min) + `"}`)}
	}
	note := at.Add(5 * time.Minute)
	cases := []struct {
		name     string
		issue    *beads.Issue
		comments []beads.Comment
		noteAt   time.Time
		hasNote  bool
		want     bool
	}{
		{"no note: a person's comment", nil, []beads.Comment{c("the-operator", "yes", 0)}, time.Time{}, false, true},
		{"no note: answered_at alone", rec(0), nil, time.Time{}, false, true},
		{"no note: a prefixed person's comment", nil, []beads.Comment{c("the-operator", "[overseer] asked", 0)}, time.Time{}, false, false},
		{"no note: the overseer agent's comment", nil, []beads.Comment{c("town/crew/overseer", "yes", 0)}, time.Time{}, false, false},
		{"no note: another agent's comment", nil, []beads.Comment{c("town/crew/bird", "yes", 0)}, time.Time{}, false, false},
		{"no note: the daemon's comment", nil, []beads.Comment{c("daemon", "yes", 0)}, time.Time{}, false, false},
		{"no note: an empty author's comment", nil, []beads.Comment{c("", "yes", 0)}, time.Time{}, false, false},
		{"no note: unparseable answered_at", &beads.Issue{Metadata: json.RawMessage(`{"answered_at":"soon"}`)}, nil, time.Time{}, false, false},
		{"no note: invalid metadata", &beads.Issue{Metadata: json.RawMessage(`{`)}, nil, time.Time{}, false, false},
		{"no note: a reply whose time does not parse", nil, []beads.Comment{{Author: "the-operator", Text: "yes"}}, time.Time{}, false, true},
		{"a note: a comment after it", nil, []beads.Comment{c("the-operator", "yes", 6)}, note, true, true},
		{"a note: a comment at its second", nil, []beads.Comment{c("the-operator", "yes", 5)}, note, true, false},
		{"a note: a comment before it", nil, []beads.Comment{c("the-operator", "yes", 4)}, note, true, false},
		{"a note: an agent's comment after it", nil, []beads.Comment{c("town/crew/overseer", "yes", 6)}, note, true, false},
		{"a note: a record after it", rec(6), nil, note, true, true},
		{"a note: a record at its second", rec(5), nil, note, true, false},
		{"a note whose time does not parse: unparseable reply", nil, []beads.Comment{{Author: "the-operator", Text: "yes"}}, time.Time{}, true, false},
		{"a note whose time does not parse: valid-time reply", nil, []beads.Comment{c("the-operator", "yes", 6)}, time.Time{}, true, true},
	}
	for _, tc := range cases {
		if got := OperatorReplied(tc.issue, tc.comments, tc.noteAt, tc.hasNote); got != tc.want {
			t.Errorf("%s: OperatorReplied = %v, want %v", tc.name, got, tc.want)
		}
	}
}

const askBody = "## Question\nRetry once?\n\n## Recommended answer\nYes.\n\n## Held work\n- gt-abc1 (the rework)\n- stub: split the landing gate\nnone\n\n## Facts\nTwo of ten passed on retry.\n"

func TestAskParsesTheBodyGtAskFiles(t *testing.T) {
	t.Parallel()
	ask, err := ParseAsk("  Retry policy  ", askBody, AskOptions{Priority: Priority})
	if err != nil {
		t.Fatal(err)
	}
	if ask.Title != "Retry policy" {
		t.Errorf("title = %q, want it trimmed", ask.Title)
	}
	wantHolds := []Hold{{ID: "gt-abc1"}, {Stub: "split the landing gate"}}
	if !reflect.DeepEqual(ask.Holds, wantHolds) {
		t.Errorf("holds = %+v, want %+v", ask.Holds, wantHolds)
	}

	// What it files reads back as the same Question, Recommended and Held.
	f := Parse(&beads.Issue{Title: ask.Title, Description: ask.Body})
	if f.Question != "Retry once?" || f.Recommended != "Yes." || f.Malformed {
		t.Errorf("parsed back %+v, want the question and the recommended answer", f)
	}
	if !reflect.DeepEqual(f.Held, []string{"gt-abc1"}) {
		t.Errorf("held read back = %v, want the one bead id", f.Held)
	}
}

func TestAskRefusesWhatOperatorCannotAnswer(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, title, body, want string
	}{
		{"no title", " ", askBody, "title"},
		{"title over the limit", strings.Repeat("x", TitleMax+1), askBody, "over the 120 limit"},
		{"no question section", "t", "## Recommended answer\nYes.", `"## Question"`},
		{"empty question section", "t", "## Question\n  \n## Recommended answer\nYes.", `"## Question"`},
		{"no recommended answer", "t", "## Question\nRetry?\n## Facts\nf", `"## Recommended answer"`},
		{"held line that is no id", "t", "## Question\nq\n## Recommended answer\nr\n## Held work\n- the rework\n", "not a bead id"},
		{"empty stub title", "t", "## Question\nq\n## Recommended answer\nr\n## Held work\n- stub:\n", "empty stub"},
	}
	for _, tc := range cases {
		_, err := ParseAsk(tc.title, tc.body, AskOptions{Priority: Priority})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one naming %q", tc.name, err, tc.want)
		}
	}
}

// A flag beyond what a question can be filed at is refused by name, so the
// operator reads which argument to fix rather than which section of the body.
func TestAskRefusesAPriorityOrEffortItCannotFile(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, want string
		opts       AskOptions
	}{
		{"priority above bd's range", "--priority 9", AskOptions{Priority: 9}},
		{"priority below bd's range", "--priority -1", AskOptions{Priority: -1}},
		{"effort gt ask does not write", `--effort "x"`, AskOptions{Priority: Priority, Effort: "x"}},
		{"effort in the wrong case", `--effort "Quick"`, AskOptions{Priority: Priority, Effort: "Quick"}},
	}
	for _, tc := range cases {
		_, err := ParseAsk("t", askBody, tc.opts)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one naming %q", tc.name, err, tc.want)
		}
	}
}

func TestAskHeldWorkAndFactsAreOptional(t *testing.T) {
	t.Parallel()
	ask, err := ParseAsk("t", "## Question\nq\n## Recommended answer\nr", AskOptions{Priority: Priority})
	if err != nil || len(ask.Holds) != 0 {
		t.Errorf("ParseAsk = %+v, %v; want a question that holds nothing", ask, err)
	}
}

// The question is a bead, so its priority is the bead's own and does not have
// to be read back out of the body. The effort tag is a label, written only when
// gt ask was given one: a question filed without it carries no tag at all.
func TestAskCarriesThePriorityAndEffortItWasGiven(t *testing.T) {
	t.Parallel()
	ask, err := ParseAsk("t", "## Question\nq\n## Recommended answer\nr", AskOptions{Priority: 1, Effort: EffortQuick})
	if err != nil {
		t.Fatal(err)
	}
	if ask.Priority != 1 || ask.Effort != EffortQuick {
		t.Errorf("ParseAsk = priority %d effort %q, want P1 with the quick tag", ask.Priority, ask.Effort)
	}
	if want := []string{Label, "effort:quick"}; !reflect.DeepEqual(ask.Labels(), want) {
		t.Errorf("labels = %v, want %v", ask.Labels(), want)
	}
	none, err := ParseAsk("t", "## Question\nq\n## Recommended answer\nr", AskOptions{Priority: Priority})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{Label}; !reflect.DeepEqual(none.Labels(), want) {
		t.Errorf("labels = %v, want %v: a question with no effort tag carries no label for one", none.Labels(), want)
	}
}

// The effort tag is read off the bead's labels, so the three readers of a
// question see the tag gt ask wrote without a parse of their own.
func TestEffortOfReadsTheTagOffTheLabels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		labels []string
		want   string
	}{
		{"no labels", nil, ""},
		{"only the question label", []string{Label}, ""},
		{"the tag alone", []string{"effort:session"}, "session"},
		{"the tag beside the question label", []string{Label, "effort:quick"}, "quick"},
		{"another label's punctuation is not a tag", []string{"efforts:quick", "gt:task"}, ""},
		{"a hand-written tag is shown as it is", []string{"effort:an hour"}, "an hour"},
	} {
		if got := EffortOf(tc.labels); got != tc.want {
			t.Errorf("%s: EffortOf(%v) = %q, want %q", tc.name, tc.labels, got, tc.want)
		}
	}
}

func TestAskReplaceStubPointsTheLineAtTheNewBead(t *testing.T) {
	t.Parallel()
	got := ReplaceStub(askBody, "split the landing gate", "hq-new9")
	if !strings.Contains(got, "\n- hq-new9\n") || strings.Contains(got, "stub:") {
		t.Errorf("body = %q, want the stub line replaced", got)
	}
	if !reflect.DeepEqual(HeldIDs(Sections(got)[HeadingHeld]), []string{"gt-abc1", "hq-new9"}) {
		t.Errorf("held = %v, want the page to list the new bead", HeldIDs(Sections(got)[HeadingHeld]))
	}
	// A stub line outside ## Held work is prose, left alone.
	prose := "## Question\n- stub: split the landing gate\n## Held work\nnone"
	if got := ReplaceStub(prose, "split the landing gate", "hq-new9"); got != prose {
		t.Errorf("body = %q, want it unchanged", got)
	}
}
