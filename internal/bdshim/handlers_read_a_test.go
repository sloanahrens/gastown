package bdshim

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/bdshim/golden"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/tracker/api"
	"github.com/steveyegge/gastown/tracker/store"
)

// The read handlers' tests answer each verb through Main, against the fixture
// the goldens were recorded from, and compare what bd printed with what the
// handler prints after the same normalization the differential test applies.
// TestDifferentialGoldens replays every golden; these tests name each verb's
// rows, so a verb whose handler is removed fails here by name.

// TestHandlersShow answers every show golden row.
func TestHandlersShow(t *testing.T) {
	t.Parallel()
	testHandlerRows(t, "show")
}

// TestHandlersList answers every list golden row and the short forms of -l and -n.
func TestHandlersList(t *testing.T) {
	t.Parallel()
	testHandlerRows(t, "list")
	testListShortFlags(t)
}

// testListShortFlags: -l answers as --label and -n as --limit, so each short form
// prints what its long form prints; of --limit and -n the last given sets the limit.
func testListShortFlags(t *testing.T) {
	t.Helper()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	tests := []struct {
		name string
		argv []string
		long []string
		rows int // rows the answer holds; 0 when the answer is compared only
	}{
		{name: "-l is --label", argv: []string{"list", "-l", "gt:agent", "--json"}, long: []string{"list", "--label", "gt:agent", "--json"}},
		{name: "-l= is --label=", argv: []string{"list", "--json", "-l=gt:agent"}, long: []string{"list", "--json", "--label=gt:agent"}},
		{name: "repeated label flags keep their order", argv: []string{"list", "--json", "-l", "fixture-label", "--label", "gt:agent"}, long: []string{"list", "--json", "--label", "fixture-label", "--label", "gt:agent"}},
		{name: "-n 1 prints one row", argv: []string{"list", "-n", "1", "--json"}, long: []string{"list", "--limit", "1", "--json"}, rows: 1},
		{name: "-n= is --limit=", argv: []string{"list", "--json", "-n=1"}, long: []string{"list", "--json", "--limit=1"}, rows: 1},
		{name: "--limit 5 then -n 1 prints one row", argv: []string{"list", "--limit", "5", "-n", "1", "--json"}, long: []string{"list", "--limit", "1", "--json"}, rows: 1},
		{name: "-n 1 then --limit 3 prints three rows", argv: []string{"list", "-n", "1", "--limit", "3", "--json"}, long: []string{"list", "--limit", "3", "--json"}, rows: 3},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := listAnswer(t, town, fixture, tc.argv)
			if want := listAnswer(t, town, fixture, tc.long); !bytes.Equal(got, want) {
				t.Errorf("%v: answer = %q, want the answer of %v, %q", tc.argv, got, tc.long, want)
			}
			if tc.rows == 0 {
				return
			}
			var answer struct {
				Data []json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(got, &answer); err != nil || len(answer.Data) != tc.rows {
				t.Errorf("%v: answer = %q, want %d rows", tc.argv, got, tc.rows)
			}
		})
	}
}

// listAnswer is the answer the shim prints for argv, which must exit 0.
func listAnswer(t *testing.T, town string, fixture []fixtureBead, argv []string) []byte {
	t.Helper()
	env, stdout, stderr := fixtureEnv(t, town, fixture, argv)
	if code := Main(env); code != 0 {
		t.Fatalf("%v: exit code is %d, want 0 (stderr %q)", argv, code, stderr.String())
	}
	return stdout.Bytes()
}

// TestHandlersChildren answers every children golden row.
func TestHandlersChildren(t *testing.T) {
	t.Parallel()
	testHandlerRows(t, "children")
}

// TestShowIncludeCommentsPrintsTheComments: show --json --include-comments
// prints the comments showRows read to count them, with beads.Comment's
// members in order and without comments_omitted; a bead with no comment has
// neither member. Without the flag the row still carries comments_omitted and
// prints no comments.
func TestShowIncludeCommentsPrintsTheComments(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	commentBlock := strings.Join([]string{
		`"comments": [`,
		`  {`,
		`    "id": "fx-1-comment",`,
		`    "issue_id": "fx-1",`,
		`    "author": "fixture",`,
		`    "text": "fixture comment on fx-1",`,
		`    "created_at": "2026-01-01T00:00:00Z"`,
		`  }`,
		`],`,
	}, "\n      ")
	tests := []struct {
		name    string
		argv    []string
		want    []string
		notWant []string
		ordered []string
	}{
		{
			name:    "with the flag prints the bead's comments",
			argv:    []string{"show", "--json", "--include-comments", "fx-1"},
			want:    []string{commentBlock, `"comment_count": 1,`},
			notWant: []string{`"comments_omitted"`},
			ordered: []string{`"dependencies": [`, `"comments": [`, `"dependent_count": 0`},
		},
		{
			name:    "with the flag and no comments prints neither member",
			argv:    []string{"show", "--json", "--include-comments", "fx-2"},
			want:    []string{`"comment_count": 0,`},
			notWant: []string{`"comments"`, `"comments_omitted"`},
		},
		{
			name:    "without the flag still omits the comments",
			argv:    []string{"show", "--json", "fx-1"},
			want:    []string{`"comment_count": 1,`, `"comments_omitted": true,`},
			notWant: []string{`"comments"`},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, stdout, stderr := fixtureEnv(t, town, fixture, tc.argv)
			if code := Main(env); code != 0 {
				t.Fatalf("%v: exit code is %d, want 0 (stderr %q)", tc.argv, code, stderr.String())
			}
			answer := stdout.String()
			for _, want := range tc.want {
				if !strings.Contains(answer, want) {
					t.Errorf("%v: answer = %q, want it to hold %q", tc.argv, answer, want)
				}
			}
			for _, notWant := range tc.notWant {
				if strings.Contains(answer, notWant) {
					t.Errorf("%v: answer = %q, want no %s member", tc.argv, answer, notWant)
				}
			}
			previous := -1
			for _, member := range tc.ordered {
				at := strings.Index(answer, member)
				if at <= previous {
					t.Errorf("%v: answer = %q, want %s after the member before it", tc.argv, answer, member)
				}
				previous = at
			}
		})
	}
}

// TestShowPrintsDesignAcceptanceNotesAndAssignee: show --json prints a bead's
// design, acceptance criteria, notes and assignee with their values, in bd's
// member order (gt-6sv7vz).
func TestShowPrintsDesignAcceptanceNotesAndAssignee(t *testing.T) {
	t.Parallel()
	fields := specTestFields()
	stdout := runSpecFieldRow(t, []string{"show", "--json", "fx-1"}, fields)
	if want := wantSpecRowOrder(fields); !strings.Contains(stdout, want) {
		t.Errorf("show: answer = %q, want it to hold %q", stdout, want)
	}
}

// TestListPrintsDesignAcceptanceNotesAndAssignee: list --json prints the same
// four members with their values, in bd's member order (gt-6sv7vz).
func TestListPrintsDesignAcceptanceNotesAndAssignee(t *testing.T) {
	t.Parallel()
	fields := specTestFields()
	stdout := runSpecFieldRow(t, []string{"list", "--json", "--id", "fx-1"}, fields)
	if want := wantSpecRowOrder(fields); !strings.Contains(stdout, want) {
		t.Errorf("list: answer = %q, want it to hold %q", stdout, want)
	}
}

// TestShowAndListOmitEmptyDesignAcceptanceNotesAndAssignee: a bead with none of
// the four prints none of those keys, in the show row and in the list row
// (gt-6sv7vz).
func TestShowAndListOmitEmptyDesignAcceptanceNotesAndAssignee(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		argv []string
	}{
		{name: "show", argv: []string{"show", "--json", "fx-1"}},
		{name: "list", argv: []string{"list", "--json", "--id", "fx-1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stdout := runSpecFieldRow(t, tc.argv, api.Issue{})
			for _, member := range []string{`"design"`, `"acceptance_criteria"`, `"notes"`, `"assignee"`} {
				if strings.Contains(stdout, member) {
					t.Errorf("%s with none of the four: answer = %q, want no %s member", tc.name, stdout, member)
				}
			}
		})
	}
}

// TestShowAndListPrintOwnerAndCreatedBy: show --json and list --json print a
// bead's owner and created_by with their values, in bd's member order:
// issue_type, assignee, owner, created_at, created_by, updated_at.
func TestShowAndListPrintOwnerAndCreatedBy(t *testing.T) {
	t.Parallel()
	fields := ownerTestFields()
	tests := []struct {
		name string
		argv []string
	}{
		{name: "show", argv: []string{"show", "--json", "fx-1"}},
		{name: "list", argv: []string{"list", "--json", "--id", "fx-1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stdout := runSpecFieldRow(t, tc.argv, fields)
			if want := wantOwnerRowOrder(fields); !strings.Contains(stdout, want) {
				t.Errorf("%s: answer = %q, want it to hold %q", tc.name, stdout, want)
			}
		})
	}
}

// TestShowAndListOmitOwnerAndCreatedBy: a bead with neither prints neither
// owner nor created_by, in the show row and in the list row.
func TestShowAndListOmitOwnerAndCreatedBy(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		argv []string
	}{
		{name: "show", argv: []string{"show", "--json", "fx-1"}},
		{name: "list", argv: []string{"list", "--json", "--id", "fx-1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stdout := runSpecFieldRow(t, tc.argv, api.Issue{})
			for _, member := range []string{`"owner"`, `"created_by"`} {
				if strings.Contains(stdout, member) {
					t.Errorf("%s with neither: answer = %q, want no %s member", tc.name, stdout, member)
				}
			}
		})
	}
}

// ownerTestFields are the assignee, owner and creator a show or list row
// prints for the owner tests.
func ownerTestFields() api.Issue {
	return api.Issue{
		Assignee:  "town/crew/history-man",
		Owner:     "town/crew/owner-man",
		CreatedBy: "town/crew/creator-man",
	}
}

// wantOwnerRowOrder is the contiguous member lines a row prints for issue_type,
// assignee, owner, created_at, created_by and updated_at, in bd's order.
func wantOwnerRowOrder(fields api.Issue) string {
	return strings.Join([]string{
		`"issue_type": "task",`,
		fmt.Sprintf(`"assignee": %q,`, fields.Assignee),
		fmt.Sprintf(`"owner": %q,`, fields.Owner),
		`"created_at": "2026-01-01T00:00:00Z",`,
		fmt.Sprintf(`"created_by": %q,`, fields.CreatedBy),
		`"updated_at": "2026-01-01T00:00:00Z",`,
	}, "\n      ")
}

// specTestFields are the four values a show or list row prints.
func specTestFields() api.Issue {
	return api.Issue{
		Design:             "the bead's design",
		AcceptanceCriteria: "- [ ] the criterion",
		Notes:              "the review verdict",
		Assignee:           "town/crew/history-man",
	}
}

// wantSpecRowOrder is the contiguous member lines a row prints for the four
// fields, in bd's order: description first, then design, acceptance criteria
// and notes, then status, priority, issue_type and assignee, then created_at
// (gt-6sv7vz).
func wantSpecRowOrder(fields api.Issue) string {
	return strings.Join([]string{
		`"description": "the bead's description",`,
		fmt.Sprintf(`"design": %q,`, fields.Design),
		fmt.Sprintf(`"acceptance_criteria": %q,`, fields.AcceptanceCriteria),
		fmt.Sprintf(`"notes": %q,`, fields.Notes),
		`"status": "open",`,
		`"priority": 2,`,
		`"issue_type": "task",`,
		fmt.Sprintf(`"assignee": %q,`, fields.Assignee),
		`"created_at": "2026-01-01T00:00:00Z",`,
	}, "\n      ")
}

// runSpecFieldRow answers one show or list row for a one-bead fixture whose
// tracker store carries fields on every issue it answers.
func runSpecFieldRow(t *testing.T, argv []string, fields api.Issue) string {
	t.Helper()
	fixture := []fixtureBead{{
		ID: "fx-1", Title: "spec bead", Description: "the bead's description",
		IssueType: "task", Priority: 2,
	}}
	town := newTown(t, routeFixture)
	env, stdout, stderr, _ := fixtureEnvWithStoreOf(t, town, fixture, argv, func(s *fixtureStore) store.Store {
		return &specFieldStore{fixtureStore: s, fields: fields}
	})
	if code := Main(env); code != 0 {
		t.Fatalf("%v: exit code is %d, want 0 (stderr %q)", argv, code, stderr.String())
	}
	return stdout.String()
}

// specFieldStore is the fixture's tracker store with design, acceptance
// criteria, notes and assignee on every issue it answers. The fixture is seeded
// through CreateParams, which carries neither design nor notes, so a test that
// checks show and list print them sets the four here (gt-6sv7vz).
type specFieldStore struct {
	*fixtureStore
	fields api.Issue
}

// GetIssues answers the fixture's issues with the four fields set.
func (s *specFieldStore) GetIssues(ctx context.Context, ids []string) (map[string]api.Issue, error) {
	found, err := s.fixtureStore.GetIssues(ctx, ids)
	if err != nil {
		return nil, err
	}
	for id, is := range found {
		found[id] = withSpecFields(is, s.fields)
	}
	return found, nil
}

// ListIssues answers the fixture's listed issues with the four fields set.
func (s *specFieldStore) ListIssues(ctx context.Context, filter api.ListFilter) (api.IssuePage, error) {
	page, err := s.fixtureStore.ListIssues(ctx, filter)
	if err != nil {
		return page, err
	}
	for i := range page.Issues {
		page.Issues[i] = withSpecFields(page.Issues[i], s.fields)
	}
	return page, nil
}

// withSpecFields copies the four spec fields, and the owner and creator the
// owner tests set, onto an issue the store answers.
func withSpecFields(is, fields api.Issue) api.Issue {
	is.Design, is.AcceptanceCriteria, is.Notes, is.Assignee =
		fields.Design, fields.AcceptanceCriteria, fields.Notes, fields.Assignee
	is.Owner, is.CreatedBy = fields.Owner, fields.CreatedBy
	return is
}

// testHandlerRows runs every golden row of verb through the shim and compares
// its answer and exit code to the golden. One case per row, named by the
// golden's file stem, so a drifting row is named.
func testHandlerRows(t *testing.T, verb string) {
	t.Helper()
	fixture, keep := readFixture(t)
	town := newTown(t, routeFixture)
	rows := handlerRowsOf(verb)
	if len(rows) == 0 {
		t.Fatalf("no %s golden row to answer", verb)
	}
	runHandlerRows(rows, keep, func(name string, check func(testing.TB, rowAnswer)) {
		t.Run(name, func(st *testing.T) {
			check(st, func(argv []string) ([]byte, []byte, int, error) {
				return runFixtureRowWithStderr(st, town, fixture, argv)
			})
		})
	})
}

// handlerRowsOf is the golden rows of verb the handler tests answer. A row the
// shim answers differently from bd by design is pinned by the differential test
// (knownSeatDivergences), not compared here.
func handlerRowsOf(verb string) []differentialRow {
	var rows []differentialRow
	for _, row := range differentialRows {
		if verbOf(row.argv) != verb {
			continue
		}
		if _, diverges := knownSeatDivergences[row.stem]; diverges {
			continue
		}
		rows = append(rows, row)
	}
	return rows
}

// rowSubtest runs one named row check. testHandlerRows passes a t.Run over the
// shim; a test passes a recorder and a canned answer.
type rowSubtest func(name string, check func(testing.TB, rowAnswer))

// runHandlerRows checks each row against its golden and reports, through the TB
// of the row's subtest, every way the answer differs. The loop that turns each
// failure into a tb.Error lives here, so a test drives it with a recording TB.
func runHandlerRows(rows []differentialRow, keep map[string]bool, subtest rowSubtest) {
	for _, row := range rows {
		subtest(row.stem, func(tb testing.TB, answer rowAnswer) {
			tb.Helper()
			want, wantExit, err := readGolden(goldenDirectory, row.stem)
			if err != nil {
				tb.Fatalf("reading the golden: %v", err)
			}
			failures, err := checkHandlerRow(row.argv, want, wantExit, answer, keep)
			if err != nil {
				tb.Fatalf("%v: %v", row.argv, err)
			}
			for _, msg := range failures {
				tb.Error(msg)
			}
		})
	}
}

// rowAnswer runs one golden row's argv through the shim and returns what it
// wrote to stdout and stderr and its exit code.
type rowAnswer func(argv []string) (stdout, stderr []byte, exit int, err error)

// checkHandlerRow answers argv through answer and returns one failure message
// for each way the answer differs from bd's golden answer (want, wantExit).
// Every message carries the shim's stderr, so a failing row names why it exited.
func checkHandlerRow(argv []string, want []byte, wantExit int, answer rowAnswer, keep map[string]bool) ([]string, error) {
	got, stderr, exit, err := answer(argv)
	if err != nil {
		return nil, err
	}
	got = golden.Normalize(got, keep)
	var failures []string
	if !bytes.Equal(got, want) {
		failures = append(failures, rowFailure(argv, "stdout differs from bd's answer\n"+lineDiff(want, got), stderr))
	}
	if exit != wantExit {
		failures = append(failures, rowFailure(argv, fmt.Sprintf("exit code is %d, want bd's %d", exit, wantExit), stderr))
	}
	return failures, nil
}

// rowFailure is the message of a row that differs from bd's answer: what differs,
// then what the shim wrote to stderr, which names why a handler exited nonzero.
// A failure that prints only the answers cannot be diagnosed from a gate log.
func rowFailure(argv []string, what string, stderr []byte) string {
	msg := fmt.Sprintf("%v: %s", argv, what)
	if text := strings.TrimSpace(string(stderr)); text != "" {
		msg += "\nshim stderr: " + text
	}
	return msg
}

// TestCheckHandlerRowReportsShimStderr: a row whose stdout and exit both differ
// from bd's answer reports both failures, and each carries the shim's stderr. The
// row check is the call runHandlerRows makes for every golden row.
func TestCheckHandlerRowReportsShimStderr(t *testing.T) {
	t.Parallel()
	argv := []string{"defer", "--reason", "x", "fx-1"}
	answer := func(argv []string) ([]byte, []byte, int, error) {
		return []byte("refused\n"), []byte("bdshim: defer fx-1: store refused\n"), 1, nil
	}
	failures, err := checkHandlerRow(argv, []byte("deferred\n"), 0, answer, nil)
	if err != nil {
		t.Fatalf("checkHandlerRow: %v", err)
	}
	if len(failures) != 2 {
		t.Fatalf("checkHandlerRow reported %d failures, want 2 (stdout and exit): %q", len(failures), failures)
	}
	for _, msg := range failures {
		for _, want := range []string{"[defer --reason x fx-1]", "shim stderr: bdshim: defer fx-1: store refused"} {
			if !strings.Contains(msg, want) {
				t.Errorf("the failure message lacks %q: %q", want, msg)
			}
		}
	}
}

// TestCheckHandlerRowReturnsAnAnswerError: a row the shim cannot answer is an
// error for the caller, not a failure message that reads as a mismatch.
func TestCheckHandlerRowReturnsAnAnswerError(t *testing.T) {
	t.Parallel()
	answer := func(argv []string) ([]byte, []byte, int, error) {
		return nil, nil, 0, errors.New("no store")
	}
	failures, err := checkHandlerRow([]string{"show", "--json", "fx-1"}, []byte("x\n"), 0, answer, nil)
	if err == nil {
		t.Fatalf("checkHandlerRow returned no error for an answer that failed; failures = %q", failures)
	}
	if len(failures) != 0 {
		t.Errorf("checkHandlerRow reported failures %q with an answer error", failures)
	}
}

// TestHandlersRowFailureShowsStderr: a failing row's message carries the shim's
// stderr, and a row with none adds nothing.
func TestHandlersRowFailureShowsStderr(t *testing.T) {
	t.Parallel()
	argv := []string{"defer", "--reason", "x", "fx-1"}
	got := rowFailure(argv, "exit code is 1, want bd's 0", []byte("bdshim: defer fx-1: store refused\n"))
	for _, want := range []string{"[defer --reason x fx-1]", "exit code is 1", "shim stderr: bdshim: defer fx-1: store refused"} {
		if !strings.Contains(got, want) {
			t.Errorf("the failure message lacks %q: %q", want, got)
		}
	}
	if quiet := rowFailure(argv, "exit code is 1, want bd's 0", nil); strings.Contains(quiet, "shim stderr") {
		t.Errorf("a row with no stderr mentions it: %q", quiet)
	}
}

// recordingTB stands in for a row's subtest: it records what the row check
// reports, so a test sees the failures testHandlerRows would print without
// failing its own test. Fatalf records and then unwinds the check, as FailNow
// stops a subtest.
type recordingTB struct {
	testing.TB
	errors []string
	fatals []string
}

// stoppedRow is the value Fatalf panics with to end a row check early.
type stoppedRow struct{}

func (r *recordingTB) Helper() {}

func (r *recordingTB) Error(args ...any) {
	r.errors = append(r.errors, fmt.Sprint(args...))
}

func (r *recordingTB) Fatalf(format string, args ...any) {
	r.fatals = append(r.fatals, fmt.Sprintf(format, args...))
	panic(stoppedRow{})
}

// TestHandlerRowsStopAtARowItCannotCheck: a row with no golden, or whose answer
// fails, stops its own check with the reason and reports no difference for it.
func TestHandlerRowsStopAtARowItCannotCheck(t *testing.T) {
	t.Parallel()
	_, keep := readFixture(t)
	failingAnswer := func(argv []string) ([]byte, []byte, int, error) {
		return nil, nil, 0, errors.New("no store")
	}
	tests := []struct {
		name   string
		row    differentialRow
		answer rowAnswer
		reason string
	}{
		{
			name:   "a row with no golden",
			row:    differentialRow{stem: "no-such-golden", argv: []string{"show", "--json", "fx-1"}},
			answer: failingAnswer,
			reason: "reading the golden",
		},
		{
			name:   "a row whose answer fails",
			row:    differentialRow{stem: "show-json", argv: []string{"show", "--json", "fx-1"}},
			answer: failingAnswer,
			reason: "no store",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tb := &recordingTB{}
			func() {
				defer func() {
					if r := recover(); r != nil && r != (stoppedRow{}) {
						panic(r)
					}
				}()
				runHandlerRows([]differentialRow{tc.row}, keep, func(_ string, check func(testing.TB, rowAnswer)) {
					check(tb, tc.answer)
				})
			}()
			if len(tb.fatals) != 1 || !strings.Contains(tb.fatals[0], tc.reason) {
				t.Errorf("the row check stopped with %q, want one stop naming %q", tb.fatals, tc.reason)
			}
			if len(tb.errors) != 0 {
				t.Errorf("a stopped row also reported %q", tb.errors)
			}
		})
	}
}

// TestHandlerRowsReportEachFailingRowWithItsStderr drives the row loop
// testHandlerRows runs. A row whose answer matches its golden records nothing;
// a row whose answer differs records each way it differs, and each message
// names the row and carries the shim's stderr.
func TestHandlerRowsReportEachFailingRowWithItsStderr(t *testing.T) {
	t.Parallel()
	_, keep := readFixture(t)
	golden, goldenExit, err := readGolden(goldenDirectory, "show-json")
	if err != nil {
		t.Fatalf("reading the golden: %v", err)
	}
	passing := differentialRow{stem: "show-json", argv: []string{"show", "--json", "fx-1"}}
	failing := differentialRow{stem: "list-json", argv: []string{"list", "--json"}}
	answer := func(argv []string) ([]byte, []byte, int, error) {
		if slices.Equal(argv, passing.argv) {
			return golden, nil, goldenExit, nil
		}
		return nil, []byte("bdshim: list: store refused\n"), 1, nil
	}
	recorded := map[string]*recordingTB{}
	runHandlerRows([]differentialRow{passing, failing}, keep, func(name string, check func(testing.TB, rowAnswer)) {
		tb := &recordingTB{}
		recorded[name] = tb
		check(tb, answer)
	})
	for _, tb := range recorded {
		if len(tb.fatals) != 0 {
			t.Fatalf("a row check stopped with %q", tb.fatals)
		}
	}
	if got := recorded[passing.stem].errors; len(got) != 0 {
		t.Errorf("the matching row %s reported %q, want nothing", passing.stem, got)
	}
	failures := recorded[failing.stem].errors
	if len(failures) != 2 {
		t.Fatalf("the failing row %s reported %d messages, want 2 (stdout and exit): %q", failing.stem, len(failures), failures)
	}
	for _, msg := range failures {
		for _, want := range []string{"[list --json]", "shim stderr: bdshim: list: store refused"} {
			if !strings.Contains(msg, want) {
				t.Errorf("the failure message lacks %q: %q", want, msg)
			}
		}
	}
}

// TestHandlersRefuseAnUnknownFlag: a flag a golden row does not cover is
// refused by name, never ignored, so a caller cannot read an unfiltered answer
// as a filtered one.
func TestHandlersRefuseAnUnknownFlag(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	tests := []struct {
		name string
		argv []string
		flag string
	}{
		{name: "show refuses --children", argv: []string{"show", "--json", "--children", "fx-parent"}, flag: "--children"},
		{name: "list refuses --assignee", argv: []string{"list", "--json", "--assignee", "operator"}, flag: "--assignee"},
		{name: "children refuses --format", argv: []string{"children", "--json", "--format", "tree", "fx-parent"}, flag: "--format"},
		{name: "list refuses a global flag before the verb", argv: []string{"--allow-stale", "list", "--json"}, flag: "--allow-stale"},
		{name: "list refuses a short flag it does not answer by its name", argv: []string{"list", "--json", "-p", "1"}, flag: "-p"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, _, stderr := fixtureEnv(t, town, fixture, tc.argv)
			if code := Main(env); code != 1 {
				t.Errorf("%v: exit code is %d, want 1", tc.argv, code)
			}
			if !strings.Contains(stderr.String(), tc.flag) {
				t.Errorf("%v: stderr = %q, want it to name %s", tc.argv, stderr.String(), tc.flag)
			}
		})
	}
}

// TestHandlersRefuseAnAnswerTheyDoNotPrint: a read the goldens record as JSON
// is refused without --json rather than printed in a shape bd did not record.
func TestHandlersRefuseAnAnswerTheyDoNotPrint(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	tests := []struct {
		name string
		argv []string
		want string
	}{
		{name: "show", argv: []string{"show", "fx-1"}, want: "show without --json"},
		{name: "list", argv: []string{"list"}, want: "list without --json"},
		{name: "children", argv: []string{"children", "fx-parent"}, want: "children without --json"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, _, stderr := fixtureEnv(t, town, fixture, tc.argv)
			if code := Main(env); code != 1 {
				t.Errorf("%v: exit code is %d, want 1", tc.argv, code)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("%v: stderr = %q, want it to hold %q", tc.argv, stderr.String(), tc.want)
			}
		})
	}
}

// TestJSONRefusalsNameTheFix: each plain-text refusal on a tracker rig names
// --json as the way to an answer, so a seat that meets it knows the next step.
func TestJSONRefusalsNameTheFix(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	tests := []struct {
		name string
		argv []string
		verb string
	}{
		{name: "show", argv: []string{"show", "fx-1"}, verb: "show"},
		{name: "list", argv: []string{"list"}, verb: "list"},
		{name: "children", argv: []string{"children", "fx-parent"}, verb: "children"},
		{name: "ready", argv: []string{"ready"}, verb: "ready"},
		{name: "blocked", argv: []string{"blocked"}, verb: "blocked"},
		{name: "query", argv: []string{"query", "status=open"}, verb: "query"},
		{name: "search", argv: []string{"search", "word"}, verb: "search"},
		{name: "create", argv: []string{"create"}, verb: "create"},
		{name: "stats", argv: []string{"stats"}, verb: "stats"},
		{name: "comments", argv: []string{"comments", "fx-1"}, verb: "comments"},
		{name: "label list", argv: []string{"label", "list", "fx-1"}, verb: "label list"},
		{name: "dep list", argv: []string{"dep", "list", "--direction", "down", "fx-1"}, verb: "dep list"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, _, stderr := fixtureEnv(t, town, fixture, tc.argv)
			if code := Main(env); code != 1 {
				t.Errorf("%v: exit code is %d, want 1", tc.argv, code)
			}
			if !strings.Contains(stderr.String(), "add --json") {
				t.Errorf("%v: stderr = %q, want it to name %q", tc.argv, stderr.String(), "add --json")
			}
			if !strings.Contains(stderr.String(), tc.verb+" without --json") {
				t.Errorf("%v: stderr = %q, want it to name the verb %q", tc.argv, stderr.String(), tc.verb)
			}
		})
	}
}

// TestHandlersRefuseOperandsTheyDoNotRead: each verb's usage names its
// operands, and one the handler cannot answer is refused rather than ignored.
func TestHandlersRefuseOperandsTheyDoNotRead(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	tests := []struct {
		name string
		argv []string
		want string
	}{
		{name: "show with no id", argv: []string{"show", "--json"}, want: "show needs an issue id"},
		{name: "list with an operand", argv: []string{"list", "--json", "fx-1"}, want: "list takes no operands"},
		{name: "children with no parent", argv: []string{"children", "--json"}, want: "children needs one parent id"},
		{name: "children with two parents", argv: []string{"children", "--json", "fx-parent", "fx-2"}, want: "children needs one parent id"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, _, stderr := fixtureEnv(t, town, fixture, tc.argv)
			if code := Main(env); code != 1 {
				t.Errorf("%v: exit code is %d, want 1", tc.argv, code)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("%v: stderr = %q, want it to hold %q", tc.argv, stderr.String(), tc.want)
			}
		})
	}
}

// TestHandlersRefuseAListFilterTheyCannotBuild: a flag combination or value the
// handler cannot turn into the store's filter is refused, not given one flag's
// meaning.
func TestHandlersRefuseAListFilterTheyCannotBuild(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	tests := []struct {
		name string
		argv []string
		want string
	}{
		{name: "--all with --status", argv: []string{"list", "--json", "--all", "--status", "open"}, want: "name one of them"},
		{name: "--limit that is not a number", argv: []string{"list", "--json", "--limit", "many"}, want: "--limit"},
		{name: "--limit below zero", argv: []string{"list", "--json", "--limit=-1"}, want: "--limit"},
		{name: "a value flag with no value", argv: []string{"list", "--json", "--label"}, want: "--label needs a value"},
		{name: "a value flag with an empty value", argv: []string{"list", "--json", "--status="}, want: "--status needs a value"},
		{name: "a value flag whose next token is empty", argv: []string{"list", "--json", "--label", ""}, want: "--label needs a value"},
		{name: "a value on a boolean flag", argv: []string{"list", "--json=true"}, want: "--json takes no value"},
		{name: "-l with no value", argv: []string{"list", "--json", "-l"}, want: "flag -l needs a value"},
		{name: "-l= with an empty inline value", argv: []string{"list", "--json", "-l="}, want: "flag -l needs a value"},
		{name: "-n with no value", argv: []string{"list", "--json", "-n"}, want: "flag -n needs a value"},
		{name: "-n with an empty value token", argv: []string{"list", "--json", "-n", ""}, want: "flag -n needs a value"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, _, stderr := fixtureEnv(t, town, fixture, tc.argv)
			if code := Main(env); code != 1 {
				t.Errorf("%v: exit code is %d, want 1", tc.argv, code)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("%v: stderr = %q, want it to hold %q", tc.argv, stderr.String(), tc.want)
			}
		})
	}
}

// TestParseReadArgsRefusesAnEmptyValue: a value flag given an empty value is
// refused, except update's --assignee, -a and --if-assignee. A flag given no
// value token at all is refused for every flag.
func TestParseReadArgsRefusesAnEmptyValue(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		command string
		argv    []string
		want    string
	}{
		{name: "update --assignee as the last word", command: "update", argv: []string{"update", "fx-1", "--assignee"}, want: "flag --assignee needs a value"},
		{name: "update -a as the last word", command: "update", argv: []string{"update", "fx-1", "-a"}, want: "flag -a needs a value"},
		{name: "update --if-assignee as the last word", command: "update", argv: []string{"update", "fx-1", "--if-assignee"}, want: "flag --if-assignee needs a value"},
		{name: "close --if-assignee with an empty value token", command: "close", argv: []string{"close", "--if-assignee", "", "fx-1"}, want: "flag --if-assignee needs a value"},
		{name: "update --title with an empty value token", command: "update", argv: []string{"update", "--title", "", "fx-1"}, want: "flag --title needs a value"},
		{name: "update --title= with an empty inline value", command: "update", argv: []string{"update", "--title=", "fx-1"}, want: "flag --title needs a value"},
		{name: "list --assignee with an empty value token", command: "list", argv: []string{"list", "--assignee", "", "--json"}, want: "flag --assignee needs a value"},
		{name: "list --assignee= with an empty inline value", command: "list", argv: []string{"list", "--assignee=", "--json"}, want: "flag --assignee needs a value"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := parseReadArgs(tc.command, tc.argv); err == nil || err.Error() != tc.want {
				t.Errorf("parseReadArgs(%v) = %v, want the refusal %q", tc.argv, err, tc.want)
			}
		})
	}
}

// guardRecorder records each update guard the shim sends.
type guardRecorder struct {
	*fixtureStore
	guards []api.Guard
}

func (s *guardRecorder) UpdateIssue(ctx context.Context, id string, patch api.UpdatePatch, g api.Guard) error {
	s.guards = append(s.guards, g)
	return s.fixtureStore.UpdateIssue(ctx, id, patch, g)
}

func (s *guardRecorder) sawEmptyAssignee() bool {
	return slices.ContainsFunc(s.guards, func(g api.Guard) bool { return g.IfAssignee != nil && *g.IfAssignee == "" })
}

// TestIfAssigneeEmptyGuard: update sends an empty --if-assignee as a set guard,
// in both spellings. The write lands, or a held bead exits 13 and is unchanged.
func TestIfAssigneeEmptyGuard(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	const bead = "fx-2"
	tests := []struct {
		name   string
		argv   []string
		holder bool
		code   int
	}{
		{name: "update --if-assignee empty token", argv: []string{"update", "--if-assignee", "", "--title", "guarded", bead}},
		{name: "update --if-assignee= attached", argv: []string{"update", "--if-assignee=", "--title", "guarded", bead}},
		{name: "update refuses a held bead", argv: []string{"update", "--if-assignee", "", "--title", "guarded", bead}, holder: true, code: bdGuardExit},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := &guardRecorder{}
			env, stdout, stderr, st := fixtureEnvWithStoreOf(t, town, fixture, tc.argv, func(s *fixtureStore) store.Store {
				rec.fixtureStore = s
				return rec
			})
			if tc.holder {
				if err := st.Claim(api.WithIdentity(t.Context(), api.Identity{Actor: "holder", Scope: api.ScopeAdmin}), bead); err != nil {
					t.Fatalf("claiming %s: %v", bead, err)
				}
			}
			if code := Main(env); code != tc.code {
				t.Fatalf("%v: exit code is %d, want %d (stderr %q)", tc.argv, code, tc.code, stderr.String())
			}
			if !rec.sawEmptyAssignee() {
				t.Errorf("%v: no empty-assignee guard reached the store", tc.argv)
			}
			got, err := st.GetIssues(t.Context(), []string{bead})
			if err != nil {
				t.Fatalf("%v: reading %s back: %v", tc.argv, bead, err)
			}
			is := got[bead]
			if tc.holder {
				if stdout.Len() != 0 {
					t.Errorf("%v: wrote %q for a refused guard", tc.argv, stdout.String())
				}
				if is.Status != "in_progress" || is.Assignee != "holder" || is.Title != "fixture bead two" {
					t.Errorf("%v: held bead changed: status %q assignee %q title %q", tc.argv, is.Status, is.Assignee, is.Title)
				}
			} else if is.Title != "guarded" {
				t.Errorf("%v: title is %q, want %q", tc.argv, is.Title, "guarded")
			}
		})
	}
}

// TestHandlersRefuseAStoreTheyCannotOpen: a tracker rig whose connection
// settings are missing fails loudly instead of answering from nowhere.
func TestHandlersRefuseAStoreTheyCannotOpen(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	env, stdout, stderr := fixtureEnv(t, town, fixture, []string{"show", "--json", "fx-1"})
	// The seat has no tracker endpoint: backend.Open must refuse rather than
	// fall back to another store.
	env.Getenv = func(string) string { return "" }
	if code := Main(env); code != 1 {
		t.Errorf("show with no TRACKER_URL: exit code is %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "TRACKER_URL") {
		t.Errorf("show with no TRACKER_URL: stderr = %q, want it to name TRACKER_URL", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("show with no TRACKER_URL: wrote %q, want nothing", stdout.String())
	}
}

// TestHandlersRefuseADecisionWithNoTownRoot: the router hands a handler the
// town it resolved, and the handler opens the store in it. A decision without
// one names no store, so every read refuses rather than walking the filesystem
// for a town of its own.
func TestHandlersRefuseADecisionWithNoTownRoot(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		argv    []string
		handler Handler
	}{
		{name: "show", argv: []string{"show", "--json", "fx-1"}, handler: showHandler},
		{name: "list", argv: []string{"list", "--json"}, handler: listHandler},
		{name: "children", argv: []string{"children", "--json", "fx-parent"}, handler: childrenHandler},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stderr := &bytes.Buffer{}
			env := Env{
				Args:   tc.argv,
				Getenv: func(string) string { return "" },
				Stdout: &bytes.Buffer{}, Stderr: stderr,
			}
			if code := tc.handler(env, Decision{Tracker: true, Route: beads.Route{Prefix: "fx-"}}); code != 1 {
				t.Errorf("%s with no town root: exit code is %d, want 1", tc.name, code)
			}
			if !strings.Contains(stderr.String(), "no town root") {
				t.Errorf("%s with no town root: stderr = %q, want it to say the town root is missing", tc.name, stderr.String())
			}
		})
	}
}

// TestBDShowRowRefusesADependencyWithNoTarget: bd prints a dependency's target
// fields, so an answer without the target would print a bead the store never
// described. The branch is defensive — every dependency the tracker returns
// names a bead it holds — so the row builder is driven directly.
func TestBDShowRowRefusesADependencyWithNoTarget(t *testing.T) {
	t.Parallel()
	is := &beads.Issue{ID: "fx-1", Dependencies: []beads.IssueDep{{ID: "fx-2", DependencyType: "blocks"}}}
	if _, err := bdShowRow(is, map[string]*beads.Issue{}, 0); err == nil {
		t.Fatal("bdShowRow passed a dependency whose target the store did not answer")
	}
}

// TestPrintBDAnswerReportsAWriteFailure: a failed write is the shim's error,
// not a silent success.
func TestPrintBDAnswerReportsAWriteFailure(t *testing.T) {
	t.Parallel()
	if err := printBDAnswer(failingWriter{}, bdListAnswer{}); err == nil {
		t.Fatal("printBDAnswer passed a write that failed")
	}
}

// failingWriter is an output stream that refuses every write.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write refused") }

// TestPrintBDAnswerReportsAValueItCannotRender: an answer the printer cannot
// marshal is the shim's error, not a half-written answer.
func TestPrintBDAnswerReportsAValueItCannotRender(t *testing.T) {
	t.Parallel()
	if err := printBDAnswer(failingWriter{}, make(chan int)); err == nil {
		t.Fatal("printBDAnswer passed a value it could not render")
	}
}

// TestShowRowsReportsEachStoreFailure: every read a show answer makes can fail,
// and each failure names what it was reading.
func TestShowRowsReportsEachStoreFailure(t *testing.T) {
	t.Parallel()
	withDep := &beads.Issue{ID: "fx-1", Dependencies: []beads.IssueDep{{ID: "fx-2", DependencyType: "blocks"}}}
	tests := []struct {
		name  string
		store stubReadStore
		want  string
	}{
		{
			name:  "the named beads cannot be read",
			store: stubReadStore{showMultiple: func([]string) (map[string]*beads.Issue, error) { return nil, errors.New("read refused") }},
			want:  "show fx-1: read refused",
		},
		{
			name:  "a named id is not there",
			store: stubReadStore{showMultiple: func([]string) (map[string]*beads.Issue, error) { return map[string]*beads.Issue{}, nil }},
			want:  "show fx-1: issue not found",
		},
		{
			name: "a bead it depends on is not there",
			store: stubReadStore{
				showMultiple: func(ids []string) (map[string]*beads.Issue, error) {
					if slices.Equal(ids, []string{"fx-1"}) {
						return map[string]*beads.Issue{"fx-1": withDep}, nil
					}
					return map[string]*beads.Issue{}, nil
				},
				comments: func(string) ([]beads.Comment, error) { return nil, nil },
			},
			want: "did not answer the bead fx-2",
		},
		{
			name: "the beads it depends on cannot be read",
			store: stubReadStore{showMultiple: func(ids []string) (map[string]*beads.Issue, error) {
				if slices.Equal(ids, []string{"fx-1"}) {
					return map[string]*beads.Issue{"fx-1": withDep}, nil
				}
				return nil, errors.New("targets refused")
			}},
			want: "reading the beads they depend on: targets refused",
		},
		{
			name: "its comments cannot be read",
			store: stubReadStore{
				showMultiple: func(ids []string) (map[string]*beads.Issue, error) {
					if slices.Equal(ids, []string{"fx-1"}) {
						return map[string]*beads.Issue{"fx-1": withDep}, nil
					}
					return map[string]*beads.Issue{}, nil
				},
				comments: func(string) ([]beads.Comment, error) { return nil, errors.New("comments refused") },
			},
			want: "reading its comments: comments refused",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := showRows(tc.store, []string{"fx-1"}, false)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("showRows = %v, want it to hold %q", err, tc.want)
			}
		})
	}
}

// TestListRowsKeepsTheCommentCountTheListFilled: a list row's comment count is
// the one the list read answered, not one the handler reads again.
func TestListRowsKeepsTheCommentCountTheListFilled(t *testing.T) {
	t.Parallel()
	st := stubReadStore{showMultiple: func(ids []string) (map[string]*beads.Issue, error) {
		out := map[string]*beads.Issue{}
		for _, id := range ids {
			out[id] = &beads.Issue{ID: id}
		}
		return out, nil
	}}
	rows, err := listRows(st, []*beads.Issue{{ID: "fx-1", CommentCount: 3}})
	if err != nil {
		t.Fatalf("listRows: %v", err)
	}
	if rows[0].CommentCount != 3 {
		t.Errorf("the row's comment count is %d, want the 3 the list read filled", rows[0].CommentCount)
	}
}

// TestListAndChildrenRowsRefuseABeadTheStoreDidNotAnswer: a bead the list read
// returned and the link read did not would print a row without its links, so
// the page is refused instead.
func TestListAndChildrenRowsRefuseABeadTheStoreDidNotAnswer(t *testing.T) {
	t.Parallel()
	st := stubReadStore{showMultiple: func([]string) (map[string]*beads.Issue, error) { return map[string]*beads.Issue{}, nil }}
	if _, err := listRows(st, []*beads.Issue{{ID: "fx-1"}}); err == nil || !strings.Contains(err.Error(), "fx-1") {
		t.Errorf("listRows = %v, want it to refuse the bead the store did not answer", err)
	}
	if _, err := childrenRows(st, []*beads.Issue{{ID: "fx-1"}}); err == nil || !strings.Contains(err.Error(), "fx-1") {
		t.Errorf("childrenRows = %v, want it to refuse the bead the store did not answer", err)
	}
}

// TestListAndChildrenRowsReportAReadTheyCannotMake: the one read that answers
// every row's links can fail, and the page is the shim's error then, not a page
// of rows without their links.
func TestListAndChildrenRowsReportAReadTheyCannotMake(t *testing.T) {
	t.Parallel()
	st := stubReadStore{showMultiple: func([]string) (map[string]*beads.Issue, error) { return nil, errors.New("links refused") }}
	for name, rows := range map[string]func(readStore, []*beads.Issue) ([]bdListIssue, error){
		"listRows":     listRows,
		"childrenRows": childrenRows,
	} {
		if _, err := rows(st, []*beads.Issue{{ID: "fx-1"}}); err == nil || !strings.Contains(err.Error(), "links refused") {
			t.Errorf("%s = %v, want it to report the read it could not make", name, err)
		}
	}
}

// TestChildrenRowsReportsACommentReadItCannotMake: a child's comment count
// cannot be guessed, so a failed read is the shim's error and it names the
// child.
func TestChildrenRowsReportsACommentReadItCannotMake(t *testing.T) {
	t.Parallel()
	st := stubReadStore{
		showMultiple: func(ids []string) (map[string]*beads.Issue, error) {
			out := map[string]*beads.Issue{}
			for _, id := range ids {
				out[id] = &beads.Issue{ID: id}
			}
			return out, nil
		},
		comments: func(string) ([]beads.Comment, error) { return nil, errors.New("comments refused") },
	}
	if _, err := childrenRows(st, []*beads.Issue{{ID: "fx-1"}}); err == nil || !strings.Contains(err.Error(), "fx-1's comments") {
		t.Errorf("childrenRows = %v, want it to name the child whose comments it could not read", err)
	}
}

// stubReadStore is a store whose reads a test scripts. A read the test did not
// script refuses; ShowMultiple answers no beads when it is not scripted at all.
type stubReadStore struct {
	showMultiple func([]string) (map[string]*beads.Issue, error)
	list         func(beads.ListOptions) ([]*beads.Issue, error)
	children     func(string) ([]*beads.Issue, error)
	comments     func(string) ([]beads.Comment, error)
}

func (s stubReadStore) ShowMultiple(ids []string) (map[string]*beads.Issue, error) {
	if s.showMultiple == nil {
		return map[string]*beads.Issue{}, nil
	}
	return s.showMultiple(ids)
}

func (s stubReadStore) List(opts beads.ListOptions) ([]*beads.Issue, error) {
	if s.list == nil {
		return nil, errors.New("stubReadStore: List was not scripted")
	}
	return s.list(opts)
}

func (s stubReadStore) Children(parentID string) ([]*beads.Issue, error) {
	if s.children == nil {
		return nil, errors.New("stubReadStore: Children was not scripted")
	}
	return s.children(parentID)
}

func (s stubReadStore) Comments(id string) ([]beads.Comment, error) {
	if s.comments == nil {
		return nil, errors.New("stubReadStore: Comments was not scripted")
	}
	return s.comments(id)
}

// TestShowPrintsTheStoresRevision: show --json prints the revision the store
// holds after a write, and still prints bd's initial revision 0 for a bead the
// store reports no revision for.
func TestShowPrintsTheStoresRevision(t *testing.T) {
	t.Parallel()
	fixture := []fixtureBead{{ID: "fx-1", Title: "revision bead", IssueType: "task"}}
	town := newTown(t, routeFixture)
	t.Run("after a write", func(t *testing.T) {
		t.Parallel()
		env, stdout, stderr, st := fixtureEnvWithStore(t, town, fixture, []string{"show", "--json", "fx-1"})
		status := "in_progress"
		if err := st.UpdateIssue(t.Context(), "fx-1", api.UpdatePatch{Status: &status}, api.Guard{}); err != nil {
			t.Fatalf("writing fx-1: %v", err)
		}
		issues, err := st.GetIssues(t.Context(), []string{"fx-1"})
		if err != nil {
			t.Fatalf("reading fx-1 back: %v", err)
		}
		want := issues["fx-1"].Revision
		if want == nil || *want == 0 {
			t.Fatalf("fx-1 revision after the write = %v, want a nonzero revision", want)
		}
		if code := Main(env); code != 0 {
			t.Fatalf("show --json fx-1: exit code is %d, want 0 (stderr %q)", code, stderr.String())
		}
		if got := showRevision(t, stdout.Bytes()); got != *want {
			t.Errorf("show --json revision = %d, want the store's %d", got, *want)
		}
	})
	t.Run("no reported revision", func(t *testing.T) {
		t.Parallel()
		env, stdout, stderr, st := fixtureEnvWithStoreOf(t, town, fixture, []string{"show", "--json", "fx-1"}, func(s *fixtureStore) store.Store {
			return &noRevisionStore{fixtureStore: s}
		})
		// The seeded bead holds a revision, so a 0 from show proves it read
		// through the wrapper and mapped the wrapper's nil revision to 0.
		seeded, err := st.GetIssues(t.Context(), []string{"fx-1"})
		if err != nil {
			t.Fatalf("reading the seeded fx-1: %v", err)
		}
		if rev := seeded["fx-1"].Revision; rev == nil || *rev == 0 {
			t.Fatalf("seeded fx-1 revision = %v, want a nonzero revision", rev)
		}
		if code := Main(env); code != 0 {
			t.Fatalf("show --json fx-1: exit code is %d, want 0 (stderr %q)", code, stderr.String())
		}
		if got := showRevision(t, stdout.Bytes()); got != 0 {
			t.Errorf("show --json revision = %d, want 0 when the store reports none", got)
		}
	})
}

// showRevision decodes the one issue in a show --json answer and returns its
// revision.
func showRevision(t *testing.T, answer []byte) int64 {
	t.Helper()
	var parsed bdShowAnswer
	if err := json.Unmarshal(answer, &parsed); err != nil {
		t.Fatalf("decoding show --json answer %q: %v", answer, err)
	}
	if len(parsed.Data) != 1 {
		t.Fatalf("show --json answer holds %d issues, want 1", len(parsed.Data))
	}
	return parsed.Data[0].Revision
}

// noRevisionStore is the fixture's tracker store reporting no revision on
// every issue it answers.
type noRevisionStore struct{ *fixtureStore }

func (s *noRevisionStore) GetIssues(ctx context.Context, ids []string) (map[string]api.Issue, error) {
	found, err := s.fixtureStore.GetIssues(ctx, ids)
	for id, is := range found {
		is.Revision = nil
		found[id] = is
	}
	return found, err
}
