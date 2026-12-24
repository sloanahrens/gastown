package bdshim

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// The auxiliary handlers' tests answer each verb through Main against the
// fixture the goldens were recorded from, compare what bd printed with what the
// handler prints, and drive each refusal the handlers can make: a flag they do
// not answer, a subcommand they do not answer, a missing operand, a store that
// does not hold the id, a store that refuses the write, and a stream that
// refuses the answer.

// TestHandlersComments answers every comments golden row.
func TestHandlersComments(t *testing.T) {
	t.Parallel()
	testHandlerRows(t, "comments")
}

// TestHandlersLabel answers every label golden row.
func TestHandlersLabel(t *testing.T) {
	t.Parallel()
	testHandlerRows(t, "label")
}

// TestHandlersRefuseAnAuxCommandTheyCannotAnswer: a flag, a subcommand or an
// operand the goldens do not cover is refused by name before any read or
// write, so a caller never gets an answer wider than it asked for.
func TestHandlersRefuseAnAuxCommandTheyCannotAnswer(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	tests := []struct {
		name string
		argv []string
		want string
	}{
		{name: "comments refuses --author", argv: []string{"comments", "--json", "--author", "fixture", "fx-1"}, want: "--author"},
		{name: "comments without --json", argv: []string{"comments", "fx-1"}, want: "comments without --json"},
		{name: "comments with no id", argv: []string{"comments", "--json"}, want: "comments needs an issue id"},
		{name: "comments with two ids", argv: []string{"comments", "--json", "fx-1", "fx-2"}, want: "comments takes one issue id"},
		{name: "label remove is refused by name", argv: []string{"label", "remove", "fx-1", "fixture-label"}, want: "label remove is not implemented"},
		{name: "a bare label is refused by name", argv: []string{"label"}, want: "label is not implemented"},
		{name: "label list refuses --json=false", argv: []string{"label", "list", "--json=false", "fx-1"}, want: "--json takes no value"},
		{name: "label list without --json", argv: []string{"label", "list", "fx-1"}, want: "label list without --json"},
		{name: "label list with no id", argv: []string{"label", "list", "--json"}, want: "label list needs an issue id"},
		{name: "label list with two ids", argv: []string{"label", "list", "--json", "fx-1", "fx-2"}, want: "label list takes one issue id"},
		// bd's operand table gives the last operand to the label slot, so a
		// command with one operand names a label and no issue.
		{name: "label add with only a label", argv: []string{"label", "add", "fixture-label"}, want: "label add needs an issue id"},
		{name: "label add with an empty label", argv: []string{"label", "add", "fx-1", ""}, want: "label add needs a label"},
		{name: "label add refuses --json", argv: []string{"label", "add", "--json", "fx-1", "fixture-label"}, want: "--json"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, stdout, stderr := fixtureEnv(t, town, fixture, tc.argv)
			if code := Main(env); code != 1 {
				t.Errorf("%v: exit code is %d, want 1", tc.argv, code)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("%v: stderr = %q, want it to hold %q", tc.argv, stderr.String(), tc.want)
			}
			if stdout.Len() != 0 {
				t.Errorf("%v: wrote %q, want nothing before a refusal", tc.argv, stdout.String())
			}
		})
	}
}

// TestHandlersRefuseAnAuxCommandWhoseStoreCannotAnswer: a store that cannot be
// opened, or one that does not hold the id, stops the verb rather than printing
// an answer or a write line for work that did not happen.
func TestHandlersRefuseAnAuxCommandWhoseStoreCannotAnswer(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	for _, argv := range [][]string{
		{"comments", "--json", "fx-9"},
		{"label", "list", "--json", "fx-9"},
		{"label", "add", "fx-9", "a-label"},
	} {
		t.Run(strings.Join(argv, " "), func(t *testing.T) {
			t.Parallel()
			env, stdout, stderr := fixtureEnv(t, town, fixture, argv)
			if code := Main(env); code != 1 {
				t.Errorf("%v: exit code is %d, want 1", argv, code)
			}
			if stderr.Len() == 0 {
				t.Errorf("%v: stderr is empty, want the shim's refusal", argv)
			}
			if stdout.Len() != 0 {
				t.Errorf("%v: wrote %q, want nothing for an id the store does not hold", argv, stdout.String())
			}
		})
	}
	t.Run("no tracker endpoint", func(t *testing.T) {
		t.Parallel()
		env, stdout, stderr := fixtureEnv(t, town, fixture, []string{"comments", "--json", "fx-1"})
		env.Getenv = func(string) string { return "" }
		if code := Main(env); code != 1 {
			t.Errorf("comments with no TRACKER_URL: exit code is %d, want 1", code)
		}
		if !strings.Contains(stderr.String(), "TRACKER_URL") {
			t.Errorf("comments with no TRACKER_URL: stderr = %q, want it to name TRACKER_URL", stderr.String())
		}
		if stdout.Len() != 0 {
			t.Errorf("comments with no TRACKER_URL: wrote %q, want nothing", stdout.String())
		}
	})
}

// TestLabelListAnswersNoLabelsAsAnEmptyArray: an issue with no labels answers
// bd's empty array, not a null the caller would have to tell apart.
func TestLabelListAnswersNoLabelsAsAnEmptyArray(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	env, stdout, stderr := fixtureEnv(t, town, fixture, []string{"label", "list", "--json", "fx-2"})
	if code := Main(env); code != 0 {
		t.Fatalf("label list fx-2: exit code is %d, want 0 (stderr %q)", code, stderr.String())
	}
	if want := "{\n  \"data\": [],\n  \"schema_version\": 1\n}\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
}

// TestLabelAddWritesTheLabelItReports: the line the handler prints is the write
// it made, so the label is in the store when it is printed.
func TestLabelAddWritesTheLabelItReports(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	env, stdout, stderr, st := fixtureEnvWithStore(t, town, fixture, []string{"label", "add", "fx-2", "added-by-test"})
	if code := Main(env); code != 0 {
		t.Fatalf("label add: exit code is %d, want 0 (stderr %q)", code, stderr.String())
	}
	if want := "✓ Added label 'added-by-test' to fx-2\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	is, err := st.GetIssues(t.Context(), []string{"fx-2"})
	if err != nil {
		t.Fatalf("reading fx-2 back: %v", err)
	}
	if labels := is["fx-2"].Labels; len(labels) != 1 || labels[0] != "added-by-test" {
		t.Errorf("fx-2 labels = %v, want [added-by-test]", labels)
	}
}

// TestAddLabelsReportsAnAnswerItCannotWrite: bd's line for each label is the
// write's receipt, so a stream that refuses it fails the verb.
func TestAddLabelsReportsAnAnswerItCannotWrite(t *testing.T) {
	t.Parallel()
	st := stubAuxLabelStore{update: func(string, beads.UpdateOptions) error { return nil }}
	stderr := &bytes.Buffer{}
	env := Env{Stdout: failingWriter{}, Stderr: stderr}
	if code := addLabels(env, st, []string{"fx-1"}, []string{"a"}); code != 1 {
		t.Errorf("exit code is %d, want 1 for a write that failed", code)
	}
	if !strings.Contains(stderr.String(), "writing bd's answer") {
		t.Errorf("stderr = %q, want the write failure named", stderr.String())
	}
}

// TestAddLabelsReportsEachRefusedIdAndKeepsGoing: bd writes the ids one at a
// time, so one the store refuses is reported, the rest still get their line,
// and the verb exits 1.
func TestAddLabelsReportsEachRefusedIdAndKeepsGoing(t *testing.T) {
	t.Parallel()
	st := stubAuxLabelStore{update: func(id string, _ beads.UpdateOptions) error {
		if id == "fx-9" {
			return errors.New("refused")
		}
		return nil
	}}
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	env := Env{Stdout: stdout, Stderr: stderr}
	if code := addLabels(env, st, []string{"fx-9", "fx-1"}, []string{"a"}); code != bdFailureExit {
		t.Errorf("exit code is %d, want %d", code, bdFailureExit)
	}
	if !strings.Contains(stderr.String(), "fx-9") {
		t.Errorf("stderr = %q, want the refused id named", stderr.String())
	}
	if want := "✓ Added label 'a' to fx-1\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
}

// TestAddLabelsRefusesAnEmptyLabelSet: a call naming no label writes nothing
// and exits 1, so it is never reported as a label the caller added.
func TestAddLabelsRefusesAnEmptyLabelSet(t *testing.T) {
	t.Parallel()
	st := stubAuxLabelStore{update: func(string, beads.UpdateOptions) error {
		t.Error("a label set the call did not name was written")
		return nil
	}}
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	env := Env{Stdout: stdout, Stderr: stderr}
	if code := addLabels(env, st, []string{"fx-1"}, nil); code != 1 {
		t.Errorf("exit code is %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "label add needs a label") {
		t.Errorf("stderr = %q, want it to say a label is missing", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing", stdout.String())
	}
}

// TestCommentsAddRefusesBeforeAnyWrite: a call with no id, no text, blank text,
// no author, or a flag the verb does not answer is refused by name before the
// store is opened, so no comment is written.
func TestCommentsAddRefusesBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	tests := []struct {
		name   string
		argv   []string
		actors map[string]string
		want   string
	}{
		{name: "no id", argv: []string{"comments", "add", "--author", "fixture"}, actors: map[string]string{"BD_ACTOR": "fixture"}, want: "comments add needs an issue id"},
		{name: "no text", argv: []string{"comments", "add", "--author", "fixture", "fx-1"}, actors: map[string]string{"BD_ACTOR": "fixture"}, want: "no comment text provided (use positional args or -f to read from file)"},
		{name: "blank text", argv: []string{"comments", "add", "--author", "fixture", "fx-1", "   "}, actors: map[string]string{"BD_ACTOR": "fixture"}, want: "comment text cannot be empty"},
		{name: "empty text", argv: []string{"comments", "add", "--author", "fixture", "fx-1", ""}, actors: map[string]string{"BD_ACTOR": "fixture"}, want: "comment text cannot be empty"},
		{name: "no author", argv: []string{"comments", "add", "fx-1", "hello"}, actors: map[string]string{"BD_ACTOR": "", "BEADS_ACTOR": ""}, want: "comments add needs an author: pass --author or set BD_ACTOR or BEADS_ACTOR for tracker rig fx-"},
		{name: "--author names another actor", argv: []string{"comments", "add", "--author", "alice", "fx-1", "hello"}, actors: map[string]string{"BD_ACTOR": "bot"}, want: "comments add --author must name the caller for tracker rig fx-"},
		{name: "-a names another actor", argv: []string{"comments", "add", "-a", "alice", "fx-1", "hello"}, actors: map[string]string{"BD_ACTOR": "bot"}, want: "comments add --author must name the caller for tracker rig fx-"},
		{name: "--author with no caller", argv: []string{"comments", "add", "--author", "alice", "fx-1", "hello"}, actors: map[string]string{"BD_ACTOR": "", "BEADS_ACTOR": ""}, want: "comments add --author must name the caller for tracker rig fx-"},
		{name: "refuses --json", argv: []string{"comments", "add", "--json", "--author", "fixture", "fx-1", "hello"}, actors: map[string]string{"BD_ACTOR": "fixture"}, want: "flag --json is not implemented"},
		{name: "refuses --stdin", argv: []string{"comments", "add", "--author", "fixture", "--stdin", "fx-1"}, actors: map[string]string{"BD_ACTOR": "fixture"}, want: "flag --stdin is not implemented"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, stdout, stderr := fixtureEnv(t, town, fixture, tc.argv)
			env = withActors(env, tc.actors)
			if code := Main(env); code != 1 {
				t.Errorf("%v: exit code is %d, want 1", tc.argv, code)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("%v: stderr = %q, want it to hold %q", tc.argv, stderr.String(), tc.want)
			}
			if stdout.Len() != 0 {
				t.Errorf("%v: wrote %q, want nothing before a refusal", tc.argv, stdout.String())
			}
		})
	}
}

// withActors returns env with the named variables overridden, so a row names
// its caller without the fixture's own environment.
func withActors(env Env, actors map[string]string) Env {
	orig := env.Getenv
	env.Getenv = func(name string) string {
		if v, ok := actors[name]; ok {
			return v
		}
		return orig(name)
	}
	return env
}

// TestCommentAuthorReadsTheCallerAndRefusesAnotherAuthor: the author is the
// caller, BD_ACTOR else BEADS_ACTOR, and --author or -a is accepted only when it
// names that caller. With no caller the call is refused rather than left to the
// token's actor. A row with a refusal names the message it gets.
func TestCommentAuthorReadsTheCallerAndRefusesAnotherAuthor(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		argv    []string
		env     map[string]string
		want    string
		refusal string
	}{
		{name: "--author names the caller", argv: []string{"comments", "add", "--author", "alice", "fx-1", "hi"}, env: map[string]string{"BD_ACTOR": "alice", "BEADS_ACTOR": "beads"}, want: "alice"},
		{name: "-a names the caller", argv: []string{"comments", "add", "-a", "alice", "fx-1", "hi"}, env: map[string]string{"BD_ACTOR": "alice"}, want: "alice"},
		{name: "--author names the BEADS_ACTOR caller", argv: []string{"comments", "add", "--author", "beads", "fx-1", "hi"}, env: map[string]string{"BEADS_ACTOR": "beads"}, want: "beads"},
		{name: "BD_ACTOR before BEADS_ACTOR", argv: []string{"comments", "add", "fx-1", "hi"}, env: map[string]string{"BD_ACTOR": "bot", "BEADS_ACTOR": "beads"}, want: "bot"},
		{name: "BEADS_ACTOR alone", argv: []string{"comments", "add", "fx-1", "hi"}, env: map[string]string{"BEADS_ACTOR": "beads"}, want: "beads"},
		{name: "--author names another actor", argv: []string{"comments", "add", "--author", "alice", "fx-1", "hi"}, env: map[string]string{"BD_ACTOR": "bot"}, refusal: "comments add --author must name the caller for tracker rig fx-"},
		{name: "-a names another actor", argv: []string{"comments", "add", "-a", "alice", "fx-1", "hi"}, env: map[string]string{"BD_ACTOR": "bot"}, refusal: "comments add --author must name the caller for tracker rig fx-"},
		{name: "--author with no caller", argv: []string{"comments", "add", "--author", "alice", "fx-1", "hi"}, env: map[string]string{}, refusal: "comments add --author must name the caller for tracker rig fx-"},
		{name: "no author and no actor", argv: []string{"comments", "add", "fx-1", "hi"}, env: map[string]string{}, refusal: "comments add needs an author: pass --author or set BD_ACTOR or BEADS_ACTOR for tracker rig fx-"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fl, err := parseReadArgs("comments add", tc.argv)
			if err != nil {
				t.Fatalf("%v: parsing: %v", tc.argv, err)
			}
			env := Env{Getenv: func(name string) string { return tc.env[name] }}
			got, err := commentAuthor(env, fl, "fx-")
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Errorf("%v: err = %v, want a refusal holding %q", tc.argv, err, tc.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("%v: %v", tc.argv, err)
			}
			if got != tc.want {
				t.Errorf("%v: author = %q, want %q", tc.argv, got, tc.want)
			}
		})
	}
}

// commentWrite is one AddCommentAs call a stub store recorded.
type commentWrite struct{ id, author, text string }

// stubCommentStore is a store whose comment write a test scripts and records.
type stubCommentStore struct {
	writes []commentWrite
	err    error
}

func (s *stubCommentStore) AddCommentAs(id, author, text string) error {
	s.writes = append(s.writes, commentWrite{id, author, text})
	return s.err
}

// TestAddCommentWritesOnceAndPrintsBDsLine: one write as the author named, and
// the line bd prints for it.
func TestAddCommentWritesOnceAndPrintsBDsLine(t *testing.T) {
	t.Parallel()
	st := &stubCommentStore{}
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	env := Env{Stdout: stdout, Stderr: stderr}
	if code := addComment(env, st, "fx-1", "alice", "hello"); code != 0 {
		t.Fatalf("exit code is %d, want 0 (stderr %q)", code, stderr.String())
	}
	if want := []commentWrite{{"fx-1", "alice", "hello"}}; !slices.Equal(st.writes, want) {
		t.Errorf("writes = %v, want %v", st.writes, want)
	}
	if want := "Comment added to fx-1\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
}

// TestAddCommentRefusesAStoreOrAnAnswerItCannotWrite: a refused write prints
// the store's error and exits 1; an answer the stream refuses fails the verb.
func TestAddCommentRefusesAStoreOrAnAnswerItCannotWrite(t *testing.T) {
	t.Parallel()
	t.Run("store refusal", func(t *testing.T) {
		t.Parallel()
		st := &stubCommentStore{err: errors.New("tracker refused")}
		stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
		env := Env{Stdout: stdout, Stderr: stderr}
		if code := addComment(env, st, "fx-1", "alice", "hello"); code != 1 {
			t.Errorf("exit code is %d, want 1", code)
		}
		if want := "bdshim: comments add fx-1: tracker refused\n"; stderr.String() != want {
			t.Errorf("stderr = %q, want %q", stderr.String(), want)
		}
		if stdout.Len() != 0 {
			t.Errorf("stdout = %q, want nothing for a refused write", stdout.String())
		}
	})
	t.Run("answer the stream refuses", func(t *testing.T) {
		t.Parallel()
		st := &stubCommentStore{}
		stderr := &bytes.Buffer{}
		env := Env{Stdout: failingWriter{}, Stderr: stderr}
		if code := addComment(env, st, "fx-1", "alice", "hello"); code != 1 {
			t.Errorf("exit code is %d, want 1", code)
		}
		if !strings.Contains(stderr.String(), "writing bd's answer") {
			t.Errorf("stderr = %q, want the write failure named", stderr.String())
		}
	})
}

// TestCommentsAddWritesThroughTheTracker: the verb answers through Main, and
// the comment it wrote reads back on comments --json with the author named.
func TestCommentsAddWritesThroughTheTracker(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	env, stdout, stderr := fixtureEnv(t, town, fixture, []string{"comments", "add", "--author", "fixture", "fx-2", "hello"})
	env = withActors(env, map[string]string{"BD_ACTOR": "fixture"})
	if code := Main(env); code != 0 {
		t.Fatalf("comments add fx-2: exit code is %d, want 0 (stderr %q)", code, stderr.String())
	}
	if want := "Comment added to fx-2\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	env.Args = []string{"comments", "--json", "fx-2"}
	stdout.Reset()
	if code := Main(env); code != 0 {
		t.Fatalf("comments fx-2: exit code is %d, want 0 (stderr %q)", code, stderr.String())
	}
	var answer bdCommentsAnswer
	if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil {
		t.Fatalf("reading comments --json: %v", err)
	}
	if len(answer.Data) == 0 {
		t.Fatal("comments fx-2 holds no comment after the write")
	}
	last := answer.Data[len(answer.Data)-1]
	if last.Author != "fixture" || last.Text != "hello" {
		t.Errorf("last comment = author %q text %q, want author fixture text hello", last.Author, last.Text)
	}
}

// TestCommentsAddWritesTheJoinedWordsAsTheNamedAuthor: the positional words are
// one comment joined with single spaces, and it is written as --author, else
// BD_ACTOR, else BEADS_ACTOR, and --author or -a must name the caller. Each row
// reads the comment back from the store, so a write as the wrong author or with
// the wrong text fails the row.
func TestCommentsAddWritesTheJoinedWordsAsTheNamedAuthor(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	words := []string{"hello", "there", "friend"}
	tests := []struct {
		name   string
		argv   []string
		actors map[string]string
		author string
	}{
		{name: "--author names the caller", argv: []string{"comments", "add", "--author", "fixture", "fx-2", "hello", "there", "friend"}, actors: map[string]string{"BD_ACTOR": "fixture"}, author: "fixture"},
		{name: "-a names the caller", argv: []string{"comments", "add", "-a", "fixture", "fx-2", "hello", "there", "friend"}, actors: map[string]string{"BD_ACTOR": "fixture"}, author: "fixture"},
		{name: "BD_ACTOR", argv: []string{"comments", "add", "fx-2", "hello", "there", "friend"}, actors: map[string]string{"BD_ACTOR": "bot", "BEADS_ACTOR": "beads"}, author: "bot"},
		{name: "BEADS_ACTOR", argv: []string{"comments", "add", "fx-2", "hello", "there", "friend"}, actors: map[string]string{"BD_ACTOR": "", "BEADS_ACTOR": "beads"}, author: "beads"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, stdout, stderr := fixtureEnv(t, town, fixture, tc.argv)
			env = withActors(env, tc.actors)
			if code := Main(env); code != 0 {
				t.Fatalf("%v: exit code is %d, want 0 (stderr %q)", tc.argv, code, stderr.String())
			}
			if want := "Comment added to fx-2\n"; stdout.String() != want {
				t.Errorf("%v: stdout = %q, want %q", tc.argv, stdout.String(), want)
			}
			env.Args = []string{"comments", "--json", "fx-2"}
			stdout.Reset()
			if code := Main(env); code != 0 {
				t.Fatalf("comments fx-2: exit code is %d, want 0 (stderr %q)", code, stderr.String())
			}
			var answer bdCommentsAnswer
			if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil {
				t.Fatalf("reading comments --json: %v", err)
			}
			if len(answer.Data) == 0 {
				t.Fatal("comments fx-2 holds no comment after the write")
			}
			last := answer.Data[len(answer.Data)-1]
			if want := strings.Join(words, " "); last.Text != want || last.Author != tc.author {
				t.Errorf("last comment = author %q text %q, want author %q text %q", last.Author, last.Text, tc.author, want)
			}
		})
	}
}

// commentTexts reads the comments on id back through comments --json, oldest
// first, so a row counts what the store holds after its write or its refusal.
func commentTexts(t *testing.T, env Env, id string) []bdComment {
	t.Helper()
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	read := env
	read.Args = []string{"comments", "--json", id}
	read.Stdout = stdout
	read.Stderr = stderr
	if code := Main(read); code != 0 {
		t.Fatalf("comments %s: exit code is %d, want 0 (stderr %q)", id, code, stderr.String())
	}
	var answer bdCommentsAnswer
	if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil {
		t.Fatalf("reading comments --json: %v", err)
	}
	return answer.Data
}

// fileReader returns a ReadFile seam that answers every path with contents.
func fileReader(contents string) func(string) ([]byte, error) {
	return func(string) ([]byte, error) { return []byte(contents), nil }
}

// TestCommentsAddReadsItsTextFromTheFileAndWritesItOnce: --file and -f are one
// flag. The comment is the file's contents, read through Env.ReadFile, and it
// is written once as the caller.
func TestCommentsAddReadsItsTextFromTheFileAndWritesItOnce(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	const contents = "hello from the file\n"
	for _, flag := range []string{"--file", "-f"} {
		t.Run(flag, func(t *testing.T) {
			t.Parallel()
			env, stdout, stderr := fixtureEnv(t, town, fixture, []string{"comments", "add", "--author", "fixture", flag, "notes.txt", "fx-2"})
			env = withActors(env, map[string]string{"BD_ACTOR": "fixture"})
			var paths []string
			env.ReadFile = func(path string) ([]byte, error) {
				paths = append(paths, path)
				return []byte(contents), nil
			}
			before := commentTexts(t, env, "fx-2")
			if code := Main(env); code != 0 {
				t.Fatalf("%s: exit code is %d, want 0 (stderr %q)", flag, code, stderr.String())
			}
			if want := []string{"notes.txt"}; !slices.Equal(paths, want) {
				t.Errorf("%s: read %v, want %v", flag, paths, want)
			}
			if want := "Comment added to fx-2\n"; stdout.String() != want {
				t.Errorf("%s: stdout = %q, want %q", flag, stdout.String(), want)
			}
			after := commentTexts(t, env, "fx-2")
			if n := len(after) - len(before); n != 1 {
				t.Fatalf("%s: comments on fx-2 grew by %d, want one write", flag, n)
			}
			if last := after[len(after)-1]; last.Author != "fixture" || last.Text != contents {
				t.Errorf("%s: last comment = author %q text %q, want author fixture text %q", flag, last.Author, last.Text, contents)
			}
		})
	}
}

// TestCommentsAddRefusesAFileBeforeAnyWrite: a --file that comes with positional
// text, a second file flag, a file that cannot be read, or a file that is blank
// is refused by name before any comment is written. A row with no read scripted
// fails if the file is read at all.
func TestCommentsAddRefusesAFileBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	tests := []struct {
		name string
		argv []string
		read func(string) ([]byte, error)
		want string
	}{
		{name: "--file with positional text", argv: []string{"comments", "add", "--author", "fixture", "--file", "notes.txt", "fx-2", "hello"}, want: "comments add takes text or --file, not both"},
		{name: "-f with positional text", argv: []string{"comments", "add", "--author", "fixture", "-f", "notes.txt", "fx-2", "hello"}, want: "comments add takes text or --file, not both"},
		{name: "--file and -f together", argv: []string{"comments", "add", "--author", "fixture", "--file", "a.txt", "-f", "b.txt", "fx-2"}, want: "comments add takes one --file or -f"},
		{name: "an unreadable file", argv: []string{"comments", "add", "--author", "fixture", "--file", "notes.txt", "fx-2"}, read: func(string) ([]byte, error) { return nil, errors.New("permission denied") }, want: "reading the comment file notes.txt: permission denied"},
		{name: "a blank file", argv: []string{"comments", "add", "--author", "fixture", "--file", "notes.txt", "fx-2"}, read: fileReader("  \n\t\n"), want: "comment text cannot be empty"},
		{name: "an empty file", argv: []string{"comments", "add", "--author", "fixture", "-f", "notes.txt", "fx-2"}, read: fileReader(""), want: "comment text cannot be empty"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, stdout, stderr := fixtureEnv(t, town, fixture, tc.argv)
			env = withActors(env, map[string]string{"BD_ACTOR": "fixture"})
			env.ReadFile = func(path string) ([]byte, error) {
				if tc.read == nil {
					t.Errorf("%v: %s was read before the refusal", tc.argv, path)
					return nil, errors.New("no read was scripted")
				}
				return tc.read(path)
			}
			before := commentTexts(t, env, "fx-2")
			if code := Main(env); code != 1 {
				t.Errorf("%v: exit code is %d, want 1", tc.argv, code)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("%v: stderr = %q, want it to hold %q", tc.argv, stderr.String(), tc.want)
			}
			if stdout.Len() != 0 {
				t.Errorf("%v: wrote %q, want nothing before a refusal", tc.argv, stdout.String())
			}
			if after := commentTexts(t, env, "fx-2"); len(after) != len(before) {
				t.Errorf("%v: a refused write left %d new comments, want none", tc.argv, len(after)-len(before))
			}
		})
	}
}

// TestCommentsAddWithNoReadFileReadsTheDisk: the zero Env has no ReadFile, so
// --file and -f read the path through os.ReadFile, and a real file under the
// test's own directory is the comment written.
func TestCommentsAddWithNoReadFileReadsTheDisk(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	const contents = "from the disk"
	path := filepath.Join(t.TempDir(), "comment.txt")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("writing the comment file: %v", err)
	}
	for _, flag := range []string{"--file", "-f"} {
		t.Run(flag, func(t *testing.T) {
			t.Parallel()
			env, stdout, stderr := fixtureEnv(t, town, fixture, []string{"comments", "add", "--author", "fixture", flag, path, "fx-2"})
			env = withActors(env, map[string]string{"BD_ACTOR": "fixture"})
			if env.ReadFile != nil {
				t.Fatal("fixtureEnv set ReadFile, so this row would not reach os.ReadFile")
			}
			if code := Main(env); code != 0 {
				t.Fatalf("%s %s: exit code is %d, want 0 (stderr %q)", flag, path, code, stderr.String())
			}
			if want := "Comment added to fx-2\n"; stdout.String() != want {
				t.Errorf("%s: stdout = %q, want %q", flag, stdout.String(), want)
			}
			after := commentTexts(t, env, "fx-2")
			if len(after) == 0 {
				t.Fatalf("%s: fx-2 holds no comment after the write", flag)
			}
			if last := after[len(after)-1]; last.Text != contents {
				t.Errorf("%s: last comment text = %q, want %q", flag, last.Text, contents)
			}
		})
	}
}

// TestProcessEnvWiresTheFileSeam: the production wiring hands the caller's
// reader to Env.ReadFile, so osEnv's os.ReadFile and a test's own reader reach
// the handler through the same field.
func TestProcessEnvWiresTheFileSeam(t *testing.T) {
	t.Parallel()
	var read []string
	env := processEnv(nil, nil, nil, nil, nil, func(path string) ([]byte, error) {
		read = append(read, path)
		return []byte("scripted"), nil
	}, nil, &bytes.Buffer{}, &bytes.Buffer{})
	got, err := env.ReadFile("notes.txt")
	if err != nil || string(got) != "scripted" {
		t.Errorf("ReadFile = %q, %v; want the scripted reader's answer", got, err)
	}
	if want := []string{"notes.txt"}; !slices.Equal(read, want) {
		t.Errorf("the scripted reader saw %v, want %v", read, want)
	}
}

// stubAuxLabelStore is a store whose label write a test scripts.
type stubAuxLabelStore struct {
	show   func(string) (*beads.Issue, error)
	update func(string, beads.UpdateOptions) error
}

func (s stubAuxLabelStore) Show(id string) (*beads.Issue, error) {
	if s.show == nil {
		return nil, errors.New("stubAuxLabelStore: Show was not scripted")
	}
	return s.show(id)
}

func (s stubAuxLabelStore) Update(id string, opts beads.UpdateOptions) error {
	return s.update(id, opts)
}
