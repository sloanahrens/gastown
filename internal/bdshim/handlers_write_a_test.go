package bdshim

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/tracker/api"
	"github.com/steveyegge/gastown/tracker/store"
)

// The write handlers' tests answer each verb through Main against the fixture
// the goldens were recorded from, compare what bd printed with what the handler
// prints, and drive each refusal the handler can make: a flag it does not
// answer, a store that refuses, bd's guard exit code and a partial close.

// TestHandlersCreate answers every create golden row.
func TestHandlersCreate(t *testing.T) {
	t.Parallel()
	testHandlerRows(t, "create")
}

// TestHandlersUpdate answers every update golden row.
func TestHandlersUpdate(t *testing.T) {
	t.Parallel()
	testHandlerRows(t, "update")
}

// TestHandlersClose answers every close golden row.
func TestHandlersClose(t *testing.T) {
	t.Parallel()
	testHandlerRows(t, "close")
}

// TestHandlersReopen answers every reopen golden row.
func TestHandlersReopen(t *testing.T) {
	t.Parallel()
	testHandlerRows(t, "reopen")
}

// TestHandlersRefuseAWriteTheyCannotMake: a flag, an operand or a value the
// goldens do not cover is refused by name before any write, so a caller never
// gets a write it did not ask for.
func TestHandlersRefuseAWriteTheyCannotMake(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	tests := []struct {
		name string
		argv []string
		want string
	}{
		{name: "create without --json", argv: []string{"create", "--title", "x"}, want: "create without --json"},
		{name: "create with no title", argv: []string{"create", "--json"}, want: "create needs --title"},
		{name: "create refuses --description with -d", argv: []string{"create", "--json", "--title", "x", "--description", "y", "-d", "z"}, want: "create takes --description or -d, not both"},
		{name: "create refuses an operand", argv: []string{"create", "--json", "--title", "x", "extra"}, want: "create takes no operands"},
		{name: "create refuses a type the store would misfile", argv: []string{"create", "--json", "--title", "x", "--type", "bug"}, want: "create --type bug"},
		{name: "create refuses a priority outside 0-4", argv: []string{"create", "--json", "--title", "x", "--priority", "9"}, want: "--priority"},
		{name: "create refuses the hidden --label alias by name", argv: []string{"create", "--json", "--title", "x", "--label", "a"}, want: "flag --label is not implemented"},
		{name: "create refuses --labels beside -l", argv: []string{"create", "--json", "--title", "x", "--labels", "a", "-l", "b"}, want: "create takes --labels or -l, not both"},
		{name: "create refuses a label flag that names no label", argv: []string{"create", "--json", "--title", "x", "--labels", " , "}, want: "--labels names no label"},
		{name: "create refuses --no-inherit-labels by name", argv: []string{"create", "--json", "--title", "x", "--no-inherit-labels"}, want: "flag --no-inherit-labels is not implemented"},
		{name: "create refuses --assignee beside -a", argv: []string{"create", "--json", "--title", "x", "--assignee", "a", "-a", "b"}, want: "create takes --assignee or -a, not both"},
		{name: "update with no id", argv: []string{"update", "--status", "open"}, want: "update needs an issue id"},
		{name: "update names no field", argv: []string{"update", "fx-1"}, want: "update needs a field to change"},
		{name: "update with a blank title", argv: []string{"update", "--title", "   ", "fx-1"}, want: "title cannot be empty"},
		{name: "update with a blank description", argv: []string{"update", "-d", " ", "fx-1"}, want: "refusing an empty --description for fx-1"},
		{name: "update refuses --reason", argv: []string{"update", "--reason", "x", "--status", "open", "fx-1"}, want: "--reason"},
		{name: "update refuses --notes beside --append-notes", argv: []string{"update", "--notes", "a", "--append-notes", "b", "fx-1"}, want: "update takes --notes or --append-notes, not both"},
		{name: "update refuses --type", argv: []string{"update", "--type", "bug", "fx-1"}, want: "--type"},
		{name: "update refuses --allow-empty-description", argv: []string{"update", "--allow-empty-description", "-d", " ", "fx-1"}, want: "--allow-empty-description"},
		{name: "update refuses --acceptance-criteria", argv: []string{"update", "--acceptance-criteria", "- [x] a", "fx-1"}, want: "--acceptance-criteria"},
		{name: "update refuses --claim", argv: []string{"update", "--claim", "--status", "open", "fx-1"}, want: "--claim"},
		{name: "update --claim refuses --status by name", argv: []string{"update", "--claim", "--status", "open", "fx-1"}, want: "update --claim with --status is not implemented"},
		{name: "update --claim refuses --json by name", argv: []string{"update", "--claim", "--json", "fx-1"}, want: "update --claim with --json is not implemented"},
		{name: "update --claim refuses --assignee by name", argv: []string{"update", "--claim", "--assignee", "bob", "fx-1"}, want: "update --claim with --assignee is not implemented"},
		{name: "update refuses --force", argv: []string{"update", "--force", "--status", "open", "fx-1"}, want: "--force"},
		{name: "update --if-assignee names no field", argv: []string{"update", "--if-assignee", "me", "fx-1"}, want: "update needs a field to change"},
		{name: "update --claim refuses --if-assignee by name", argv: []string{"update", "--claim", "--if-assignee", "me", "fx-1"}, want: "update --claim with --if-assignee is not implemented"},
		{name: "close with no id", argv: []string{"close", "--reason", "done"}, want: "close needs an issue id"},
		{name: "close refuses --force", argv: []string{"close", "--force", "fx-1"}, want: "--force"},
		{name: "reopen with no id", argv: []string{"reopen"}, want: "reopen needs an issue id"},
		{name: "reopen refuses --reason", argv: []string{"reopen", "--reason", "x", "fx-1"}, want: "--reason"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, _, stderr := fixtureEnv(t, town, fixture, tc.argv)
			if code := Main(env); code != 1 {
				t.Errorf("%v: exit code is %d, want 1", tc.argv, code)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("%v: stderr = %q, want it to name %q", tc.argv, stderr.String(), tc.want)
			}
		})
	}
}

// TestHandlersRefuseAStoreThatCannotAnswer: a store the handler cannot open, or
// one that refuses the write, stops the verb rather than reporting a write that
// did not happen.
func TestHandlersRefuseAStoreThatCannotAnswer(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	t.Run("no tracker endpoint", func(t *testing.T) {
		env, stdout, stderr := fixtureEnv(t, town, fixture, []string{"create", "--json", "--title", "x"})
		env.Getenv = func(string) string { return "" }
		if code := Main(env); code != 1 {
			t.Errorf("create with no TRACKER_URL: exit code is %d, want 1", code)
		}
		if !strings.Contains(stderr.String(), "TRACKER_URL") {
			t.Errorf("create with no TRACKER_URL: stderr = %q, want it to name TRACKER_URL", stderr.String())
		}
		if stdout.Len() != 0 {
			t.Errorf("create with no TRACKER_URL: wrote %q, want nothing", stdout.String())
		}
	})
	t.Run("a title the store refuses", func(t *testing.T) {
		// The tracker client refuses a title that opens with a dash, bd's own
		// flag-title guard, so the create answer must not be printed.
		env, stdout, stderr := fixtureEnv(t, town, fixture, []string{"create", "--json", "--title=-not-a-title"})
		if code := Main(env); code != 1 {
			t.Errorf("create with a flag-like title: exit code is %d, want 1", code)
		}
		if !strings.Contains(stderr.String(), beads.ErrFlagTitle.Error()) {
			t.Errorf("create with a flag-like title: stderr = %q, want the store's refusal %q", stderr.String(), beads.ErrFlagTitle)
		}
		if stdout.Len() != 0 {
			t.Errorf("create with a flag-like title: wrote %q, want nothing", stdout.String())
		}
	})
}

// TestCreateAnswersNoOwnerWithoutAnIdentity: bd stamps the git author email as
// a bead's owner, and a seat that carries none leaves the shim nothing to
// stamp. The answer then omits the member rather than printing an empty owner
// bd never wrote.
func TestCreateAnswersNoOwnerWithoutAnIdentity(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	env, stdout, _ := fixtureEnv(t, town, fixture, []string{"create", "--json", "--title", "fixture-created", "--type", "task", "--priority", "3"})
	inner := env.Getenv
	env.Getenv = func(name string) string {
		if name == ownerEmailEnv {
			return ""
		}
		return inner(name)
	}
	if code := Main(env); code != 0 {
		t.Fatalf("create without an identity: exit code is %d, want 0", code)
	}
	if strings.Contains(stdout.String(), `"owner"`) {
		t.Errorf("create without an identity: answer = %q, want no owner member", stdout.String())
	}
	if !strings.Contains(stdout.String(), `"created_by": "bdshim-record"`) {
		t.Errorf("create without an identity: answer = %q, want the store's creator kept", stdout.String())
	}
}

// TestCreateReachesTheStoreWithDescriptionAndAcceptance: --description, -d and
// --acceptance set the new bead's text, and the title and priority stay what the
// call named, so a description flag changes nothing else in the create.
func TestCreateReachesTheStoreWithDescriptionAndAcceptance(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	tests := []struct {
		name             string
		argv             []string
		desc, acceptance string
	}{
		{name: "--description sets the description", argv: []string{"create", "--json", "--title", "spec-created", "--description", "the spec"}, desc: "the spec"},
		{name: "-d sets the description", argv: []string{"create", "--json", "--title", "spec-created", "-d", "the spec"}, desc: "the spec"},
		{name: "--acceptance sets the acceptance block", argv: []string{"create", "--json", "--title", "spec-created", "--acceptance", "- [ ] a"}, acceptance: "- [ ] a"},
		{name: "a create that names neither leaves both empty", argv: []string{"create", "--json", "--title", "spec-created"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, stdout, stderr, st := fixtureEnvWithStore(t, town, fixture, tc.argv)
			if code := Main(env); code != 0 {
				t.Fatalf("%v: exit code is %d, want 0 (stderr %q)", tc.argv, code, stderr.String())
			}
			var answer struct {
				Data struct {
					ID string `json:"id"`
				} `json:"data"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil {
				t.Fatalf("%v: answer %q is not bd's JSON: %v", tc.argv, stdout.String(), err)
			}
			got, err := st.GetIssues(t.Context(), []string{answer.Data.ID})
			if err != nil {
				t.Fatalf("%v: reading the created bead back: %v", tc.argv, err)
			}
			is, ok := got[answer.Data.ID]
			if !ok {
				t.Fatalf("%v: the store holds no bead %s", tc.argv, answer.Data.ID)
			}
			if is.Title != "spec-created" || is.Priority != defaultCreatePriority {
				t.Errorf("%v: title %q priority %d, want spec-created at bd's default priority %d", tc.argv, is.Title, is.Priority, defaultCreatePriority)
			}
			if is.Description != tc.desc {
				t.Errorf("%v: description = %q, want %q", tc.argv, is.Description, tc.desc)
			}
			if is.AcceptanceCriteria != tc.acceptance {
				t.Errorf("%v: acceptance = %q, want %q", tc.argv, is.AcceptanceCriteria, tc.acceptance)
			}
		})
	}
}

// TestCreateBodyFileSetsTheDescription: --body-file reads the new bead's
// description through the injected file seam, and the store keeps the text the
// file holds, newlines and all.
func TestCreateBodyFileSetsTheDescription(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	env, stdout, stderr, st := fixtureEnvWithStore(t, town, fixture, []string{"create", "--json", "--title", "spec-created", "--body-file", "body.md"})
	var read []string
	env.ReadFile = func(path string) ([]byte, error) {
		read = append(read, path)
		return []byte("line one\nline two"), nil
	}
	if code := Main(env); code != 0 {
		t.Fatalf("create --body-file: exit code is %d, want 0 (stderr %q)", code, stderr.String())
	}
	var answer struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil {
		t.Fatalf("create --body-file: answer %q is not bd's JSON: %v", stdout.String(), err)
	}
	got, err := st.GetIssues(t.Context(), []string{answer.Data.ID})
	if err != nil {
		t.Fatalf("create --body-file: reading the created bead back: %v", err)
	}
	is, ok := got[answer.Data.ID]
	if !ok {
		t.Fatalf("create --body-file: the store holds no bead %s", answer.Data.ID)
	}
	if is.Description != "line one\nline two" {
		t.Errorf("create --body-file: description = %q, want the file's text", is.Description)
	}
	if !slices.Equal(read, []string{"body.md"}) {
		t.Errorf("create --body-file: files read = %q, want body.md once", read)
	}
}

// TestCreateBodyFileRefusesBeforeAnyWrite: a --body-file that names a second
// description, stdin, a file that cannot be read or a file of blank text is
// refused by name, and the create answers nothing. TRACKER_URL is unset in every
// row, so a refusal that came after the store was opened would name TRACKER_URL
// and fail the row's want.
func TestCreateBodyFileRefusesBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	tests := []struct {
		name string
		argv []string
		err  error
		data string
		want string
	}{
		{
			name: "--description with --body-file",
			argv: []string{"create", "--json", "--title", "spec-created", "--description", "x", "--body-file", "body.md"},
			want: "cannot specify both --body-file and --description/--body/--message",
		},
		{
			name: "-d with --body-file",
			argv: []string{"create", "--json", "--title", "spec-created", "-d", "x", "--body-file", "body.md"},
			want: "cannot specify both --body-file and --description/--body/--message",
		},
		{
			name: "stdin is refused by name",
			argv: []string{"create", "--json", "--title", "spec-created", "--body-file", "-"},
			want: "--body-file - reads stdin",
		},
		{
			name: "--stdin is refused by name",
			argv: []string{"create", "--json", "--title", "spec-created", "--stdin"},
			want: "--stdin",
		},
		{
			name: "an unreadable file names its path",
			argv: []string{"create", "--json", "--title", "spec-created", "--body-file", "body.md"},
			err:  errors.New("permission denied"),
			want: "reading the description file body.md: permission denied",
		},
		{
			name: "a blank file",
			argv: []string{"create", "--json", "--title", "spec-created", "--body-file", "body.md"},
			data: " \n\t",
			want: "refusing an empty --body-file description: the file is empty or whitespace-only",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, stdout, stderr := fixtureEnv(t, town, fixture, tc.argv)
			env.ReadFile = func(string) ([]byte, error) { return []byte(tc.data), tc.err }
			inner := env.Getenv
			env.Getenv = func(name string) string {
				if name == "TRACKER_URL" {
					return ""
				}
				return inner(name)
			}
			if code := Main(env); code != 1 {
				t.Errorf("%v: exit code is %d, want 1", tc.argv, code)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("%v: stderr = %q, want it to name %q", tc.argv, stderr.String(), tc.want)
			}
			if stdout.Len() != 0 {
				t.Errorf("%v: wrote %q, want nothing", tc.argv, stdout.String())
			}
		})
	}
}

// TestCreateAnswersTheSpecMembersInBdsOrder: bd prints a created bead's
// description after its title and its acceptance criteria before its status,
// and omits either member when the create did not set it.
func TestCreateAnswersTheSpecMembersInBdsOrder(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	t.Run("both members are printed in bd's order", func(t *testing.T) {
		t.Parallel()
		env, stdout, stderr := fixtureEnv(t, town, fixture, []string{"create", "--json", "--title", "spec-created", "--description", "the spec", "--acceptance", "- [ ] a"})
		if code := Main(env); code != 0 {
			t.Fatalf("create with a description: exit code is %d, want 0 (stderr %q)", code, stderr.String())
		}
		want := "\"title\": \"spec-created\",\n    \"description\": \"the spec\",\n    \"acceptance_criteria\": \"- [ ] a\",\n    \"status\": "
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("create with a description: answer = %q, want it to hold %q", stdout.String(), want)
		}
	})
	t.Run("a create that sets neither prints neither member", func(t *testing.T) {
		t.Parallel()
		env, stdout, stderr := fixtureEnv(t, town, fixture, []string{"create", "--json", "--title", "spec-created"})
		if code := Main(env); code != 0 {
			t.Fatalf("create without a description: exit code is %d, want 0 (stderr %q)", code, stderr.String())
		}
		for _, member := range []string{`"description"`, `"acceptance_criteria"`} {
			if strings.Contains(stdout.String(), member) {
				t.Errorf("create without a description: answer = %q, want no %s member", stdout.String(), member)
			}
		}
	})
}

// TestCreateReachesTheStoreWithLabels: --labels and -l set the new bead's labels
// through CreateOptions.Labels, and the store reads them back sorted, as bd
// prints them. The argv order that createLabels hands the store is tested by
// TestCreateLabelsKeepArgvOrder, since a read back cannot show it.
func TestCreateReachesTheStoreWithLabels(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	tests := []struct {
		name string
		argv []string
		want []string
	}{
		{name: "--labels sets the label", argv: []string{"--labels", "a"}, want: []string{"a"}},
		{name: "-l is the long form", argv: []string{"-l", "a"}, want: []string{"a"}},
		{name: "the store returns the labels sorted", argv: []string{"--labels", "b", "--labels", "a"}, want: []string{"a", "b"}},
		{name: "the store returns the labels sorted", argv: []string{"--labels", "b,a"}, want: []string{"a", "b"}},
		{name: "repeated and comma-listed values become one slice", argv: []string{"--labels", "a,b", "--labels", "c, b ,d"}, want: []string{"a", "b", "c", "d"}},
		{name: "an empty entry in a comma list is dropped", argv: []string{"--labels", "a,,b"}, want: []string{"a", "b"}},
		{name: "a spaced empty entry in a comma list is dropped", argv: []string{"--labels", "a, ,b"}, want: []string{"a", "b"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			argv := append([]string{"create", "--json", "--title", "spec-created"}, tc.argv...)
			env, stdout, stderr, st := fixtureEnvWithStore(t, town, fixture, argv)
			if code := Main(env); code != 0 {
				t.Fatalf("%v: exit code is %d, want 0 (stderr %q)", argv, code, stderr.String())
			}
			var answer struct {
				Data struct {
					ID string `json:"id"`
				} `json:"data"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil {
				t.Fatalf("%v: answer %q is not bd's JSON: %v", argv, stdout.String(), err)
			}
			got, err := st.GetIssues(t.Context(), []string{answer.Data.ID})
			if err != nil {
				t.Fatalf("%v: reading the created bead back: %v", argv, err)
			}
			is, ok := got[answer.Data.ID]
			if !ok {
				t.Fatalf("%v: the store holds no bead %s", argv, answer.Data.ID)
			}
			if !slices.Equal(is.Labels, tc.want) {
				t.Errorf("%v: labels = %q, want %q", argv, is.Labels, tc.want)
			}
		})
	}
}

// TestCreateLabelsKeepArgvOrder: createLabels, run on parsed args, keeps the
// labels in argv order across repeated and comma-listed values, each label
// trimmed and an empty entry dropped. The store and bd both read the labels back
// sorted, so only this test shows the order the shim files them in.
func TestCreateLabelsKeepArgvOrder(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		argv []string
		want []string
	}{
		{name: "repeated --labels keep argv order", argv: []string{"--labels", "b", "--labels", "a"}, want: []string{"b", "a"}},
		{name: "a comma list keeps its order", argv: []string{"--labels", "b,a"}, want: []string{"b", "a"}},
		{name: "repeated and comma-listed values keep argv order", argv: []string{"--labels", "a,b", "--labels", "c, b ,d"}, want: []string{"a", "b", "c", "d"}},
		{name: "an empty entry in a comma list is dropped", argv: []string{"--labels", "a,,b"}, want: []string{"a", "b"}},
		{name: "repeated -l keeps argv order", argv: []string{"-l", "b", "-l", "a"}, want: []string{"b", "a"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fl, err := parseReadArgs("create", tc.argv)
			if err != nil {
				t.Fatalf("%v: parseReadArgs: %v", tc.argv, err)
			}
			got, err := createLabels(fl)
			if err != nil {
				t.Fatalf("%v: createLabels: %v", tc.argv, err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("%v: createLabels = %q, want %q", tc.argv, got, tc.want)
			}
		})
	}
}

// TestCreateAnswersTheLabelsAfterUpdatedAt: bd prints a created bead's labels as
// a list after updated_at, in the store's sorted order, and omits the member
// when the create named no label.
func TestCreateAnswersTheLabelsAfterUpdatedAt(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	t.Run("the labels are printed after updated_at in the store's sorted order", func(t *testing.T) {
		t.Parallel()
		env, stdout, stderr := fixtureEnv(t, town, fixture, []string{"create", "--json", "--title", "spec-created", "--labels", "b,a"})
		if code := Main(env); code != 0 {
			t.Fatalf("create with labels: exit code is %d, want 0 (stderr %q)", code, stderr.String())
		}
		out := stdout.String()
		want := "\"labels\": [\n      \"a\",\n      \"b\"\n    ]\n  },"
		if !strings.Contains(out, want) {
			t.Errorf("create with labels: answer = %q, want it to hold %q", out, want)
		}
		if strings.Index(out, `"updated_at"`) < 0 || strings.Index(out, `"updated_at"`) > strings.Index(out, `"labels"`) {
			t.Errorf("create with labels: answer = %q, want labels after updated_at", out)
		}
	})
	t.Run("a create that names no label prints no labels member", func(t *testing.T) {
		t.Parallel()
		env, stdout, stderr := fixtureEnv(t, town, fixture, []string{"create", "--json", "--title", "spec-created"})
		if code := Main(env); code != 0 {
			t.Fatalf("create without labels: exit code is %d, want 0 (stderr %q)", code, stderr.String())
		}
		if strings.Contains(stdout.String(), `"labels"`) {
			t.Errorf("create without labels: answer = %q, want no labels member", stdout.String())
		}
	})
}

// TestCreateReachesTheStoreWithAssignee: --assignee and -a set the new bead's
// assignee through CreateOptions.Assignee, and the store reads it back. A create
// that names no assignee leaves it empty.
func TestCreateReachesTheStoreWithAssignee(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	tests := []struct {
		name string
		argv []string
		want string
	}{
		{name: "--assignee sets the assignee", argv: []string{"--assignee", "dag"}, want: "dag"},
		{name: "-a is the short form", argv: []string{"-a", "dag"}, want: "dag"},
		{name: "a create that names no assignee leaves it empty", want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			argv := append([]string{"create", "--json", "--title", "spec-created"}, tc.argv...)
			env, stdout, stderr, st := fixtureEnvWithStore(t, town, fixture, argv)
			if code := Main(env); code != 0 {
				t.Fatalf("%v: exit code is %d, want 0 (stderr %q)", argv, code, stderr.String())
			}
			var answer struct {
				Data struct {
					ID string `json:"id"`
				} `json:"data"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil {
				t.Fatalf("%v: answer %q is not bd's JSON: %v", argv, stdout.String(), err)
			}
			got, err := st.GetIssues(t.Context(), []string{answer.Data.ID})
			if err != nil {
				t.Fatalf("%v: reading the created bead back: %v", argv, err)
			}
			is, ok := got[answer.Data.ID]
			if !ok {
				t.Fatalf("%v: the store holds no bead %s", argv, answer.Data.ID)
			}
			if is.Assignee != tc.want {
				t.Errorf("%v: assignee = %q, want %q", argv, is.Assignee, tc.want)
			}
		})
	}
}

// TestCreateAssignmentReachesTheCreateOptions: createAssignment, run on parsed
// args, hands the create its assignee from --assignee or -a and its parent from
// --parent. The fixture store refuses a create that names only a parent (see
// TestCreateRefusedByTheStorePrintsItsErrorAndExitsOne), so this test reads the
// fields the create sends.
func TestCreateAssignmentReachesTheCreateOptions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		argv         []string
		wantAssignee string
		wantParent   string
	}{
		{name: "--assignee sets the assignee", argv: []string{"--assignee", "dag"}, wantAssignee: "dag"},
		{name: "-a is the short form", argv: []string{"-a", "dag"}, wantAssignee: "dag"},
		{name: "--parent sets the parent", argv: []string{"--parent", "gt-p"}, wantParent: "gt-p"},
		{name: "--assignee and --parent are both kept", argv: []string{"--assignee", "dag", "--parent", "gt-p"}, wantAssignee: "dag", wantParent: "gt-p"},
		{name: "a create that names neither has neither", argv: nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fl, err := parseReadArgs("create", tc.argv)
			if err != nil {
				t.Fatalf("%v: parseReadArgs: %v", tc.argv, err)
			}
			assignee, parent, err := createAssignment(fl)
			if err != nil {
				t.Fatalf("%v: createAssignment: %v", tc.argv, err)
			}
			if assignee != tc.wantAssignee || parent != tc.wantParent {
				t.Errorf("%v: createAssignment = (%q, %q), want (%q, %q)", tc.argv, assignee, parent, tc.wantAssignee, tc.wantParent)
			}
		})
	}
}

// TestCreateRefusedByTheStorePrintsItsErrorAndExitsOne: a create the store
// refuses stops with the store's error on stderr, exit 1, and no answer. The
// fixture store refuses a create that names a parent and no rig or id, so the
// refusal is read from the store itself and must be the message the shim prints.
func TestCreateRefusedByTheStorePrintsItsErrorAndExitsOne(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	env, stdout, stderr, st := fixtureEnvWithStore(t, town, fixture, []string{"create", "--json", "--title", "spec-created", "--parent", "gt-missing"})
	_, err := st.CreateIssue(t.Context(), api.CreateParams{Title: "spec-created", Parent: "gt-missing"})
	var refusal *api.Error
	if !errors.As(err, &refusal) {
		t.Fatalf("the store's refusal of a parent-only create is %v, want a tracker error", err)
	}
	if code := Main(env); code != 1 {
		t.Errorf("create under a refused parent: exit code is %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), refusal.Message) {
		t.Errorf("create under a refused parent: stderr = %q, want the store's refusal %q", stderr.String(), refusal.Message)
	}
	if stdout.Len() != 0 {
		t.Errorf("create under a refused parent: wrote %q, want nothing", stdout.String())
	}
}

// TestCreateAnswersTheAssigneeBetweenIssueTypeAndOwner: bd prints a created
// bead's assignee after its issue_type and before its owner, and omits the member
// when the create named none. bd's created-issue JSON has no parent member, so
// the answer never carries one.
func TestCreateAnswersTheAssigneeBetweenIssueTypeAndOwner(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	t.Run("the assignee is printed after issue_type and before owner", func(t *testing.T) {
		t.Parallel()
		env, stdout, stderr := fixtureEnv(t, town, fixture, []string{"create", "--json", "--title", "spec-created", "--assignee", "dag"})
		if code := Main(env); code != 0 {
			t.Fatalf("create with an assignee: exit code is %d, want 0 (stderr %q)", code, stderr.String())
		}
		want := "\"issue_type\": \"task\",\n    \"assignee\": \"dag\",\n    \"owner\": "
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("create with an assignee: answer = %q, want it to hold %q", stdout.String(), want)
		}
		if strings.Contains(stdout.String(), `"parent"`) {
			t.Errorf("create with an assignee: answer = %q, want no parent member", stdout.String())
		}
	})
	t.Run("a create that names no assignee prints no assignee member", func(t *testing.T) {
		t.Parallel()
		env, stdout, stderr := fixtureEnv(t, town, fixture, []string{"create", "--json", "--title", "spec-created"})
		if code := Main(env); code != 0 {
			t.Fatalf("create without an assignee: exit code is %d, want 0 (stderr %q)", code, stderr.String())
		}
		if strings.Contains(stdout.String(), `"assignee"`) {
			t.Errorf("create without an assignee: answer = %q, want no assignee member", stdout.String())
		}
	})
}

// TestWriteAnswersReportAStreamTheyCannotWrite: a write that the answer cannot
// reach the caller through is the shim's error, not a silent success.
func TestWriteAnswersReportAStreamTheyCannotWrite(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		st      writeStore
		handler func(Env, writeStore) int
	}{
		{
			name: "update",
			st:   stubWriteStore{show: showIssue("fx-1", "open"), update: allowsUpdate},
			handler: func(env Env, st writeStore) int {
				return updateIssues(env, st, []string{"fx-1"}, statusUpdate("in_progress"), false)
			},
		},
		{
			name:    "close",
			st:      stubWriteStore{close: allowsClose},
			handler: func(env Env, st writeStore) int { return closeIssues(env, st, []string{"fx-1"}, "done") },
		},
		{
			name:    "reopen",
			st:      stubWriteStore{show: showIssue("fx-1", "closed"), update: allowsUpdate},
			handler: func(env Env, st writeStore) int { return reopenIssues(env, st, []string{"fx-1"}) },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, stderr := writeEnv(failingWriter{})
			if code := tc.handler(env, tc.st); code != 1 {
				t.Errorf("%s with an unwritable answer: exit code is %d, want 1", tc.name, code)
			}
			if !strings.Contains(stderr.String(), "writing bd's answer") {
				t.Errorf("%s with an unwritable answer: stderr = %q, want the write failure", tc.name, stderr.String())
			}
		})
	}
}

// TestUpdateIssuesAnswersBdsGuardExitCode: bd exits 13 when every failure was a
// guard that did not hold and nothing was written, and 1 for any other refusal.
func TestUpdateIssuesAnswersBdsGuardExitCode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		st   writeStore
		ids  []string
		code int
		want string // a message the shim must report
	}{
		{
			name: "a guard that did not hold",
			st:   stubWriteStore{show: showIssue("fx-1", "open"), update: failsUpdate(api.GuardFailed("fx-1 has status open"))},
			ids:  []string{"fx-1"},
			code: bdGuardExit,
			want: "guard_failed",
		},
		{
			name: "another refusal",
			st:   stubWriteStore{show: showIssue("fx-1", "open"), update: failsUpdate(api.Conflict("fx-1 is held by another seat"))},
			ids:  []string{"fx-1"},
			code: bdFailureExit,
			want: "fx-1 is held by another seat",
		},
		{
			name: "an id the store does not hold",
			st:   stubWriteStore{show: failsShow(beads.ErrNotFound)},
			ids:  []string{"fx-1"},
			code: bdFailureExit,
			want: "fx-1",
		},
		{
			name: "a guard beside another refusal",
			st: stubWriteStore{
				show: func(id string) (*beads.Issue, error) {
					if id == "fx-1" {
						return nil, beads.ErrNotFound
					}
					return &beads.Issue{ID: id, Title: "fixture bead two", Status: "open"}, nil
				},
				update: failsUpdate(api.GuardFailed("fx-2 has status open")),
			},
			ids:  []string{"fx-1", "fx-2"},
			code: bdFailureExit,
			want: "fx-2",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, stderr := writeEnv(&bytes.Buffer{})
			if code := updateIssues(env, tc.st, tc.ids, statusUpdate("in_progress"), false); code != tc.code {
				t.Errorf("exit code is %d, want bd's %d", code, tc.code)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("stderr = %q, want it to hold %q", stderr.String(), tc.want)
			}
		})
	}
}

// TestUpdateIssuesPrintsBdsLinePerUpdatedBead: bd names each bead it updated,
// and a refused bead does not stop the rest of the batch.
func TestUpdateIssuesPrintsBdsLinePerUpdatedBead(t *testing.T) {
	t.Parallel()
	st := stubWriteStore{
		show: func(id string) (*beads.Issue, error) {
			if id == "fx-2" {
				return nil, api.Conflict("fx-2 is pinned")
			}
			return &beads.Issue{ID: id, Title: "fixture bead one", Status: "open"}, nil
		},
		update: allowsUpdate,
	}
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	env := Env{Args: []string{"update"}, Stdout: stdout, Stderr: stderr}
	if code := updateIssues(env, st, []string{"fx-1", "fx-2"}, statusUpdate("in_progress"), false); code != bdFailureExit {
		t.Errorf("a batch with one refusal: exit code is %d, want %d", code, bdFailureExit)
	}
	if want := "✓ Updated issue: fx-1 — fixture bead one\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	if !strings.Contains(stderr.String(), "fx-2") {
		t.Errorf("stderr = %q, want it to name the refused bead", stderr.String())
	}
}

// TestUpdateIssuesJSONPrintsTheBeadsItUpdated: with --json bd prints no line per
// bead. Each updated bead is read back with its dependency list dropped, and the
// beads print once, as one envelope, in argv order.
func TestUpdateIssuesJSONPrintsTheBeadsItUpdated(t *testing.T) {
	t.Parallel()
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	env := Env{Args: []string{"update", "--json"}, Stdout: stdout, Stderr: stderr}
	if code := updateIssues(env, everyBead(allowsUpdate, noComments), []string{"fx-1", "fx-2"}, statusUpdate("in_progress"), true); code != 0 {
		t.Fatalf("update --json of two beads: exit code is %d, want 0; stderr = %q", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "✓") {
		t.Errorf("update --json: stdout = %q, want no line per bead", stdout.String())
	}
	if !strings.HasPrefix(stdout.String(), "{\n  \"data\": [") {
		t.Errorf("update --json: stdout = %q, want bd's envelope with data first", stdout.String())
	}
	var answer bdShowAnswer
	if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil {
		t.Fatalf("update --json: stdout %q is not an envelope: %v", stdout.String(), err)
	}
	if answer.SchemaVersion != bdSchemaVersion {
		t.Errorf("update --json: schema_version is %d, want %d", answer.SchemaVersion, bdSchemaVersion)
	}
	var got []string
	for _, row := range answer.Data {
		got = append(got, row.ID)
		if row.Status != "in_progress" {
			t.Errorf("update --json: row %s has status %q, want the read-back status", row.ID, row.Status)
		}
		if row.Dependencies != nil {
			t.Errorf("update --json: row %s has dependencies %+v, want the list dropped", row.ID, row.Dependencies)
		}
	}
	if want := []string{"fx-1", "fx-2"}; !slices.Equal(got, want) {
		t.Errorf("update --json: rows = %v, want %v in argv order", got, want)
	}
}

// TestUpdateIssuesJSONPrintsOnlyTheBeadsItKept: a bead whose write or read-back
// fails is left out of bd's array and reported on stderr, and the exit code is
// the one a plain update gives. When no bead was kept nothing is printed.
func TestUpdateIssuesJSONPrintsOnlyTheBeadsItKept(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		st     writeStore
		ids    []string
		want   []string // the rows bd prints, in argv order; none prints nothing
		code   int
		stderr string
	}{
		{
			name:   "a refused write",
			st:     everyBead(refusesID("fx-2", api.Conflict("fx-2 is pinned")), noComments),
			ids:    []string{"fx-1", "fx-2", "fx-3"},
			want:   []string{"fx-1", "fx-3"},
			code:   bdFailureExit,
			stderr: "fx-2 is pinned",
		},
		{
			name:   "a read-back that fails",
			st:     everyBead(allowsUpdate, commentsRefuse("fx-2", "comments refused")),
			ids:    []string{"fx-1", "fx-2", "fx-3"},
			want:   []string{"fx-1", "fx-3"},
			code:   bdFailureExit,
			stderr: "comments refused",
		},
		{
			name:   "a guard that did not hold leaves nothing to print",
			st:     everyBead(refusesID("fx-2", api.GuardFailed("fx-2 has status open")), noComments),
			ids:    []string{"fx-2"},
			code:   bdGuardExit,
			stderr: "guard_failed",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
			env := Env{Args: []string{"update", "--json"}, Stdout: stdout, Stderr: stderr}
			if code := updateIssues(env, tc.st, tc.ids, statusUpdate("in_progress"), true); code != tc.code {
				t.Errorf("exit code is %d, want bd's %d", code, tc.code)
			}
			if !strings.Contains(stderr.String(), tc.stderr) {
				t.Errorf("stderr = %q, want it to hold %q", stderr.String(), tc.stderr)
			}
			if len(tc.want) == 0 {
				if stdout.Len() != 0 {
					t.Errorf("stdout = %q, want nothing when no bead was kept", stdout.String())
				}
				return
			}
			var answer bdShowAnswer
			if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil {
				t.Fatalf("stdout %q is not an envelope: %v", stdout.String(), err)
			}
			var got []string
			for _, row := range answer.Data {
				got = append(got, row.ID)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("rows = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestHandlersUpdateAnswersJSONWithTheBeadReadBack: update <id> --status <s>
// --json prints bd's envelope with the bead as the store reads it back, its
// dependency list dropped, and no line per bead.
func TestHandlersUpdateAnswersJSONWithTheBeadReadBack(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	env, stdout, stderr := fixtureEnv(t, town, fixture, []string{"update", "--json", "--status", "in_progress", "fx-1"})
	if code := Main(env); code != 0 {
		t.Fatalf("update --json: exit code is %d, want 0; stderr = %q", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "✓") {
		t.Errorf("update --json: stdout = %q, want no line per bead", stdout.String())
	}
	var answer bdShowAnswer
	if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil {
		t.Fatalf("update --json: stdout %q is not an envelope: %v", stdout.String(), err)
	}
	if len(answer.Data) != 1 || answer.Data[0].ID != "fx-1" || answer.Data[0].Status != "in_progress" {
		t.Fatalf("update --json: data = %+v, want fx-1 read back as in_progress", answer.Data)
	}
	if answer.Data[0].Dependencies != nil {
		t.Errorf("update --json: fx-1 has dependencies %+v, want the list dropped", answer.Data[0].Dependencies)
	}
}

// TestUpdateWritesOnlyTheFieldsItsFlagsName: each update flag, given alone, sets
// exactly its UpdateOptions field, and the store records that write and no other.
func TestUpdateWritesOnlyTheFieldsItsFlagsName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		argv []string
		want beads.UpdateOptions
	}{
		{name: "--status", argv: []string{"update", "--status", "in_progress", "fx-1"}, want: statusUpdate("in_progress")},
		{name: "--title trims its value", argv: []string{"update", "--title", "  new title ", "fx-1"}, want: beads.UpdateOptions{Title: stringPtr("new title")}},
		{name: "--description", argv: []string{"update", "--description", "new body", "fx-1"}, want: beads.UpdateOptions{Description: stringPtr("new body")}},
		{name: "-d is --description", argv: []string{"update", "-d", "new body", "fx-1"}, want: beads.UpdateOptions{Description: stringPtr("new body")}},
		{name: "--acceptance replaces the block", argv: []string{"update", "--acceptance", "- [x] done", "fx-1"}, want: beads.UpdateOptions{Acceptance: stringPtr("- [x] done")}},
		{name: "--append-notes", argv: []string{"update", "--append-notes", "new note", "fx-1"}, want: beads.UpdateOptions{AppendNotes: "new note"}},
		{name: "--notes replaces the notes", argv: []string{"update", "--notes", "new note", "fx-1"}, want: beads.UpdateOptions{Notes: stringPtr("new note")}},
		{name: "--notes= clears the notes", argv: []string{"update", "--notes=", "fx-1"}, want: beads.UpdateOptions{Notes: stringPtr("")}},
		{name: "--priority 1", argv: []string{"update", "--priority", "1", "fx-1"}, want: beads.UpdateOptions{Priority: intPtr(1)}},
		{name: "-p P2", argv: []string{"update", "-p", "P2", "fx-1"}, want: beads.UpdateOptions{Priority: intPtr(2)}},
		{name: "-s is --status", argv: []string{"update", "-s", "in_progress", "fx-1"}, want: statusUpdate("in_progress")},
		{name: "--assignee", argv: []string{"update", "--assignee", "alice", "fx-1"}, want: beads.UpdateOptions{Assignee: stringPtr("alice")}},
		{name: "-a is --assignee", argv: []string{"update", "-a", "bob", "fx-1"}, want: beads.UpdateOptions{Assignee: stringPtr("bob")}},
		{name: "repeated --add-label keeps argv order", argv: []string{"update", "--add-label", "b", "--add-label", "a", "fx-1"}, want: beads.UpdateOptions{AddLabels: []string{"b", "a"}}},
		{name: "a comma-listed --add-label is split and trimmed", argv: []string{"update", "--add-label", "a, b,c", "fx-1"}, want: beads.UpdateOptions{AddLabels: []string{"a", "b", "c"}}},
		{name: "repeated --add-label values keep the first of each", argv: []string{"update", "--add-label", "a,b", "--add-label", "b, c ,a", "fx-1"}, want: beads.UpdateOptions{AddLabels: []string{"a", "b", "c"}}},
		{name: "repeated and comma-listed --remove-label", argv: []string{"update", "--remove-label", "x,y", "--remove-label", "z", "fx-1"}, want: beads.UpdateOptions{RemoveLabels: []string{"x", "y", "z"}}},
		{name: "repeated and comma-listed --set-labels", argv: []string{"update", "--set-labels", "p", "--set-labels", "q,p", "fx-1"}, want: beads.UpdateOptions{SetLabels: []string{"p", "q"}}},
		{name: "--add-label beside --remove-label", argv: []string{"update", "--add-label", "a", "--remove-label", "b", "fx-1"}, want: beads.UpdateOptions{AddLabels: []string{"a"}, RemoveLabels: []string{"b"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fl, err := parseReadArgs("update", tc.argv)
			if err != nil {
				t.Fatalf("parseReadArgs(%v): %v", tc.argv, err)
			}
			opts, err := updateOptions(fl)
			if err != nil {
				t.Fatalf("updateOptions(%v): %v", tc.argv, err)
			}
			var written []beads.UpdateOptions
			st := stubWriteStore{
				show: showIssue("fx-1", "open"),
				update: func(_ string, got beads.UpdateOptions) error {
					written = append(written, got)
					return nil
				},
			}
			env, _ := writeEnv(&bytes.Buffer{})
			if code := updateIssues(env, st, fl.operands, opts, false); code != 0 {
				t.Fatalf("exit code is %d, want 0", code)
			}
			if len(written) != 1 || !reflect.DeepEqual(written[0], tc.want) {
				t.Errorf("writes = %+v, want one write of %+v", written, tc.want)
			}
		})
	}
}

// TestUpdateWritesEachIdOnceWithAllItsFields: flags given in one command are one
// Update call per id, and each call carries every field the command named.
func TestUpdateWritesEachIdOnceWithAllItsFields(t *testing.T) {
	t.Parallel()
	argv := []string{"update", "--title", "t", "-d", "d", "--acceptance", "a", "fx-1", "fx-2"}
	fl, err := parseReadArgs("update", argv)
	if err != nil {
		t.Fatalf("parseReadArgs(%v): %v", argv, err)
	}
	opts, err := updateOptions(fl)
	if err != nil {
		t.Fatalf("updateOptions(%v): %v", argv, err)
	}
	var ids []string
	var written []beads.UpdateOptions
	st := stubWriteStore{
		show: func(id string) (*beads.Issue, error) {
			return &beads.Issue{ID: id, Title: "t", Status: "open"}, nil
		},
		update: func(id string, got beads.UpdateOptions) error {
			ids = append(ids, id)
			written = append(written, got)
			return nil
		},
	}
	env, _ := writeEnv(&bytes.Buffer{})
	if code := updateIssues(env, st, fl.operands, opts, false); code != 0 {
		t.Fatalf("exit code is %d, want 0", code)
	}
	if want := []string{"fx-1", "fx-2"}; !slices.Equal(ids, want) {
		t.Errorf("updated ids = %v, want %v", ids, want)
	}
	want := beads.UpdateOptions{Title: stringPtr("t"), Description: stringPtr("d"), Acceptance: stringPtr("a")}
	for _, got := range written {
		if !reflect.DeepEqual(got, want) {
			t.Errorf("write = %+v, want %+v", got, want)
		}
	}
}

// TestUpdateIssuesPrintsTheTitleReadBackAfterTheWrite: bd names the bead by the
// title it has after the update, so a --title write prints the new title.
func TestUpdateIssuesPrintsTheTitleReadBackAfterTheWrite(t *testing.T) {
	t.Parallel()
	title := "old title"
	st := stubWriteStore{
		show: func(id string) (*beads.Issue, error) {
			return &beads.Issue{ID: id, Title: title, Status: "open"}, nil
		},
		update: func(_ string, got beads.UpdateOptions) error {
			if got.Title != nil {
				title = *got.Title
			}
			return nil
		},
	}
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	env := Env{Args: []string{"update"}, Stdout: stdout, Stderr: stderr}
	if code := updateIssues(env, st, []string{"fx-1"}, beads.UpdateOptions{Title: stringPtr("new title")}, false); code != 0 {
		t.Fatalf("exit code is %d, want 0; stderr = %q", code, stderr.String())
	}
	if want := "✓ Updated issue: fx-1 — new title\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
}

// TestUpdateOptionsRefusesBeforeAnyWrite: a blank title, a blank description and
// an update that names no field are refused from the flags alone, before the
// store is opened, so none of them reaches a write.
func TestUpdateOptionsRefusesBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		argv []string
		want string
	}{
		{name: "a title blank after trimming", argv: []string{"update", "--title", "   ", "fx-1"}, want: "title cannot be empty"},
		{
			name: "a blank description",
			argv: []string{"update", "-d", "\t ", "fx-1"},
			want: "refusing an empty --description for fx-1: the value is empty or whitespace-only (pass --allow-empty-description if a blank description is intended)",
		},
		{name: "a blank description names every id", argv: []string{"update", "--description", "  ", "fx-1", "fx-2"}, want: "refusing an empty --description for fx-1, fx-2: the value"},
		{name: "no field named", argv: []string{"update", "fx-1"}, want: "update needs a field to change"},
		{name: "--json names no field", argv: []string{"update", "--json", "fx-1"}, want: "update needs a field to change"},
		{name: "a priority outside 0-4", argv: []string{"update", "--priority", "5", "fx-1"}, want: `invalid priority "5" (expected 0-4 or P0-P4, not words like high/medium/low)`},
		{name: "a priority word", argv: []string{"update", "--priority", "high", "fx-1"}, want: `invalid priority "high" (expected`},
		{name: "-p outside P0-P4", argv: []string{"update", "-p", "P5", "fx-1"}, want: `invalid priority "P5" (expected`},
		{name: "a lowercase -p is refused", argv: []string{"update", "-p", "p2", "fx-1"}, want: `invalid priority "p2" (expected`},
		{name: "--set-labels beside --add-label", argv: []string{"update", "--set-labels", "a", "--add-label", "b", "fx-1"}, want: "--set-labels cannot be given with --add-label or --remove-label"},
		{name: "--set-labels beside --remove-label", argv: []string{"update", "--set-labels", "a", "--remove-label", "b", "fx-1"}, want: "--set-labels cannot be given with --add-label or --remove-label"},
		{name: "a label flag naming no label", argv: []string{"update", "--add-label", " , ", "fx-1"}, want: "--add-label names no label"},
		{name: "--notes beside --append-notes", argv: []string{"update", "--notes", "a", "--append-notes", "b", "fx-1"}, want: "update takes --notes or --append-notes, not both"},
		{name: "-s beside --status", argv: []string{"update", "--status", "open", "-s", "closed", "fx-1"}, want: "update takes --status or -s, not both"},
		{name: "-a beside --assignee", argv: []string{"update", "--assignee", "bob", "-a", "alice", "fx-1"}, want: "update takes --assignee or -a, not both"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fl, err := parseReadArgs("update", tc.argv)
			if err != nil {
				t.Fatalf("parseReadArgs(%v): %v", tc.argv, err)
			}
			if _, err := updateOptions(fl); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("updateOptions(%v) = %v, want a refusal naming %q", tc.argv, err, tc.want)
			}
		})
	}
}

// TestUpdateAssigneeEmptyClearsTheAssignee: an empty --assignee or -a given on
// argv clears the assignee rather than naming one. Each row runs parseReadArgs
// and then updateOptions, so the empty value has to come through the parser.
func TestUpdateAssigneeEmptyClearsTheAssignee(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		argv []string
	}{
		{name: "--assignee with an empty value token", argv: []string{"update", "--assignee", "", "fx-1"}},
		{name: "--assignee= with an empty inline value", argv: []string{"update", "--assignee=", "fx-1"}},
		{name: "-a with an empty value token", argv: []string{"update", "-a", "", "fx-1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fl, err := parseReadArgs("update", tc.argv)
			if err != nil {
				t.Fatalf("parseReadArgs(%v): %v", tc.argv, err)
			}
			opts, err := updateOptions(fl)
			if err != nil {
				t.Fatalf("updateOptions(%v): %v", tc.argv, err)
			}
			if opts.Assignee == nil || *opts.Assignee != "" {
				t.Errorf("Assignee = %v, want a pointer to the empty string, which clears it", opts.Assignee)
			}
		})
	}
}

// TestUpdateIssuesSendsAnEmptyAssigneeToTheStore: an empty --assignee reaches the
// store as the empty string, so the store clears the claim. Were the empty value
// dropped on the way, the store would get no assignee and leave the bead as it
// was, and the test fails.
func TestUpdateIssuesSendsAnEmptyAssigneeToTheStore(t *testing.T) {
	t.Parallel()
	fl, err := parseReadArgs("update", []string{"update", "--assignee", "", "fx-1"})
	if err != nil {
		t.Fatalf("parseReadArgs: %v", err)
	}
	opts, err := updateOptions(fl)
	if err != nil {
		t.Fatalf("updateOptions: %v", err)
	}
	var passed *string
	st := stubWriteStore{
		show: showIssue("fx-1", "open"),
		update: func(_ string, got beads.UpdateOptions) error {
			passed = got.Assignee
			return nil
		},
	}
	stdout := &bytes.Buffer{}
	env, stderr := writeEnv(stdout)
	if code := updateIssues(env, st, fl.operands, opts, false); code != 0 {
		t.Errorf("exit code is %d, want 0; stderr = %q", code, stderr.String())
	}
	if passed == nil || *passed != "" {
		t.Errorf("the store was passed assignee %v, want a pointer to the empty string", passed)
	}
}

// TestUpdateIssuesPrintsTheStoresRefusalOfAnAssigneeChange: the store, not the
// shim, enforces the live-claim fence, so the shim passes the assignee to the
// store, prints the store's refusal and exits 1 without an answer for the bead.
func TestUpdateIssuesPrintsTheStoresRefusalOfAnAssigneeChange(t *testing.T) {
	t.Parallel()
	refusal := errors.New("fx-1 is claimed in_progress by another actor; the assignee change is refused without --force")
	fl, err := parseReadArgs("update", []string{"update", "--assignee", "bob", "fx-1"})
	if err != nil {
		t.Fatalf("parseReadArgs: %v", err)
	}
	opts, err := updateOptions(fl)
	if err != nil {
		t.Fatalf("updateOptions: %v", err)
	}
	var passed *string
	st := stubWriteStore{
		show: showIssue("fx-1", "in_progress"),
		update: func(_ string, got beads.UpdateOptions) error {
			passed = got.Assignee
			return refusal
		},
	}
	stdout := &bytes.Buffer{}
	env, stderr := writeEnv(stdout)
	if code := updateIssues(env, st, fl.operands, opts, false); code != bdFailureExit {
		t.Errorf("exit code is %d, want %d", code, bdFailureExit)
	}
	if passed == nil || *passed != "bob" {
		t.Errorf("the store was passed assignee %v, want bob", passed)
	}
	if !strings.Contains(stderr.String(), refusal.Error()) {
		t.Errorf("stderr = %q, want the store's refusal %q", stderr.String(), refusal)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want no answer for the bead the store refused", stdout.String())
	}
}

// TestUpdateIfAssigneeGuardsTheWrite: update --if-assignee guards the write on
// the bead's holder. A guard that holds lets the write land; one that does not
// hold writes nothing and exits bd's guard code 13. The flag is a guard, not a
// field, so naming it alone changes nothing, and --claim sets its own guard so
// it refuses --if-assignee by name. Every row claims fx-1 to holder first.
func TestUpdateIfAssigneeGuardsTheWrite(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	tests := []struct {
		name   string
		argv   []string
		code   int
		stderr string
		title  string
	}{
		{name: "--if-assignee holds and writes", argv: []string{"update", "--if-assignee", "holder", "--title", "corrected", "fx-1"}, code: 0, title: "corrected"},
		{name: "--if-assignee= holds and writes", argv: []string{"update", "--if-assignee=holder", "--title", "corrected", "fx-1"}, code: 0, title: "corrected"},
		{name: "a guard that does not hold exits 13 and writes nothing", argv: []string{"update", "--if-assignee", "other", "--title", "corrected", "fx-1"}, code: bdGuardExit, stderr: "guard_failed", title: "fixture bead one"},
		{name: "--if-assignee alone names no field", argv: []string{"update", "--if-assignee", "holder", "fx-1"}, code: bdFailureExit, stderr: "update needs a field to change", title: "fixture bead one"},
		{name: "--claim beside --if-assignee is refused naming both flags", argv: []string{"update", "--claim", "--if-assignee", "holder", "fx-1"}, code: bdFailureExit, stderr: "update --claim with --if-assignee is not implemented", title: "fixture bead one"},
		{name: "--claim beside --if-revision is refused naming both flags", argv: []string{"update", "--claim", "--if-revision=1", "fx-1"}, code: bdFailureExit, stderr: "update --claim with --if-revision is not implemented", title: "fixture bead one"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, stdout, stderr, st := fixtureEnvWithStore(t, town, fixture, tc.argv)
			if err := st.Claim(api.WithIdentity(t.Context(), api.Identity{Actor: "holder", Scope: api.ScopeAdmin}), "fx-1"); err != nil {
				t.Fatalf("claiming fx-1: %v", err)
			}
			if code := Main(env); code != tc.code {
				t.Fatalf("%v: exit code is %d, want %d (stderr %q)", tc.argv, code, tc.code, stderr.String())
			}
			if tc.stderr != "" && !strings.Contains(stderr.String(), tc.stderr) {
				t.Errorf("%v: stderr = %q, want it to name %q", tc.argv, stderr.String(), tc.stderr)
			}
			if tc.code != 0 && stdout.Len() != 0 {
				t.Errorf("%v: wrote %q, want nothing", tc.argv, stdout.String())
			}
			got, err := st.GetIssues(t.Context(), []string{"fx-1"})
			if err != nil {
				t.Fatalf("%v: reading fx-1 back: %v", tc.argv, err)
			}
			is, ok := got["fx-1"]
			if !ok {
				t.Fatalf("%v: the store holds no bead fx-1", tc.argv)
			}
			if is.Title != tc.title {
				t.Errorf("%v: fx-1 title = %q, want %q", tc.argv, is.Title, tc.title)
			}
			if is.Status != "in_progress" || is.Assignee != "holder" {
				t.Errorf("%v: fx-1 is status %q assignee %q, want its claim unchanged", tc.argv, is.Status, is.Assignee)
			}
		})
	}
}

// TestUpdateIfRevisionGuardsTheWrite: the revision read writes; reusing it
// exits 13 with guard_failed. Malformed and separated forms are refused.
func TestUpdateIfRevisionGuardsTheWrite(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	t.Run("the revision read writes and reusing it exits 13", func(t *testing.T) {
		t.Parallel()
		env, _, stderr, st := fixtureEnvWithStore(t, town, fixture, []string{"list", "--json"})
		got, err := st.GetIssues(t.Context(), []string{"fx-1"})
		if err != nil || got["fx-1"].Revision == nil {
			t.Fatalf("reading fx-1's revision: %v (issue %+v)", err, got["fx-1"])
		}
		rev := *got["fx-1"].Revision
		env.Args = []string{"update", "--if-revision=" + strconv.FormatInt(rev, 10), "--title", "corrected", "fx-1"}
		if code := Main(env); code != 0 {
			t.Fatalf("update at revision %d: exit code is %d, want 0 (stderr %q)", rev, code, stderr.String())
		}
		stderr.Reset()
		if code := Main(env); code != bdGuardExit {
			t.Errorf("reusing revision %d: exit code is %d, want %d (stderr %q)", rev, code, bdGuardExit, stderr.String())
		}
		if !strings.Contains(stderr.String(), "guard_failed") {
			t.Errorf("reusing revision %d: stderr = %q, want guard_failed", rev, stderr.String())
		}
		if got, err := st.GetIssues(t.Context(), []string{"fx-1"}); err != nil || got["fx-1"].Title != "corrected" {
			t.Errorf("after the stale write fx-1 = %+v, err %v, want title corrected", got["fx-1"], err)
		}
	})
	tests := []struct {
		name   string
		argv   []string
		code   int
		stderr string
	}{
		{name: "abc is not a revision", argv: []string{"update", "--if-revision=abc", "--title", "corrected", "fx-1"}, code: bdFailureExit, stderr: "is not an integer revision"},
		{name: "an empty revision is refused", argv: []string{"update", "--if-revision=", "--title", "corrected", "fx-1"}, code: bdFailureExit, stderr: "is not an integer revision"},
		{name: "the separated form is refused", argv: []string{"update", "--if-revision", "5", "--title", "corrected", "fx-1"}, code: bdFailureExit, stderr: "flag --if-revision takes its value attached"},
		{name: "a revision alone names no field", argv: []string{"update", "--if-revision=1", "fx-1"}, code: bdFailureExit, stderr: "update needs a field to change"},
		{name: "zero is a revision and fails the guard", argv: []string{"update", "--if-revision=0", "--title", "corrected", "fx-1"}, code: bdGuardExit, stderr: "is not at revision 0"},
		{name: "a negative revision is sent as given", argv: []string{"update", "--if-revision=-3", "--title", "corrected", "fx-1"}, code: bdGuardExit, stderr: "is not at revision -3"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, stdout, stderr, st := fixtureEnvWithStore(t, town, fixture, tc.argv)
			if code := Main(env); code != tc.code {
				t.Errorf("%v: exit code is %d, want %d (stderr %q)", tc.argv, code, tc.code, stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.stderr) {
				t.Errorf("%v: stderr = %q, want it to name %q", tc.argv, stderr.String(), tc.stderr)
			}
			if stdout.Len() != 0 {
				t.Errorf("%v: wrote %q, want nothing", tc.argv, stdout.String())
			}
			got, err := st.GetIssues(t.Context(), []string{"fx-1"})
			if err != nil {
				t.Fatalf("%v: reading fx-1: %v", tc.argv, err)
			}
			if title := got["fx-1"].Title; title != "fixture bead one" {
				t.Errorf("%v: fx-1 title = %q, want it unchanged", tc.argv, title)
			}
		})
	}
}

// TestUpdateIfRevisionGuardsTheBodyFile: --body-file shares the update's
// options, so --if-revision guards the description write too: a stale revision
// exits 13 and leaves the description unchanged, and the revision read writes
// the file's text.
func TestUpdateIfRevisionGuardsTheBodyFile(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	const oldDescription = "The fixture's first bead. It is blocked by fx-2, a child of fx-parent, carries a label and a comment, and is the bead most rows name."
	readBody := func(string) ([]byte, error) { return []byte("line one\nline two"), nil }
	t.Run("a stale revision exits 13 and writes nothing", func(t *testing.T) {
		t.Parallel()
		env, stdout, stderr, st := fixtureEnvWithStore(t, town, fixture, []string{"update", "--if-revision=0", "--body-file", "body.md", "fx-1"})
		env.ReadFile = readBody
		if code := Main(env); code != bdGuardExit {
			t.Fatalf("update --if-revision=0 --body-file: exit code is %d, want %d (stderr %q)", code, bdGuardExit, stderr.String())
		}
		if !strings.Contains(stderr.String(), "guard_failed") {
			t.Errorf("update --if-revision=0 --body-file: stderr = %q, want guard_failed", stderr.String())
		}
		if stdout.Len() != 0 {
			t.Errorf("update --if-revision=0 --body-file: wrote %q, want nothing", stdout.String())
		}
		got, err := st.GetIssues(t.Context(), []string{"fx-1"})
		if err != nil {
			t.Fatalf("reading fx-1 back: %v", err)
		}
		if got["fx-1"].Description != oldDescription {
			t.Errorf("fx-1 description = %q, want it unchanged", got["fx-1"].Description)
		}
	})
	t.Run("the revision read writes the description", func(t *testing.T) {
		t.Parallel()
		env, _, stderr, st := fixtureEnvWithStore(t, town, fixture, []string{"list", "--json"})
		env.ReadFile = readBody
		got, err := st.GetIssues(t.Context(), []string{"fx-1"})
		if err != nil || got["fx-1"].Revision == nil {
			t.Fatalf("reading fx-1's revision: %v (issue %+v)", err, got["fx-1"])
		}
		rev := *got["fx-1"].Revision
		env.Args = []string{"update", "--if-revision=" + strconv.FormatInt(rev, 10), "--body-file", "body.md", "fx-1"}
		if code := Main(env); code != 0 {
			t.Fatalf("update at revision %d: exit code is %d, want 0 (stderr %q)", rev, code, stderr.String())
		}
		got, err = st.GetIssues(t.Context(), []string{"fx-1"})
		if err != nil {
			t.Fatalf("reading fx-1 back: %v", err)
		}
		if got["fx-1"].Description != "line one\nline two" {
			t.Errorf("fx-1 description = %q, want the file's text", got["fx-1"].Description)
		}
	})
}

// TestUpdateBodyFileSetsTheDescription: --body-file reads the description from
// the file through the injected seam, and the text is the description as
// written, newlines and all.
func TestUpdateBodyFileSetsTheDescription(t *testing.T) {
	t.Parallel()
	fl, err := parseReadArgs("update", []string{"update", "--body-file", "body.md", "fx-1"})
	if err != nil {
		t.Fatalf("parseReadArgs: %v", err)
	}
	var read []string
	env := Env{ReadFile: func(path string) ([]byte, error) {
		read = append(read, path)
		return []byte("line one\nline two\n"), nil
	}}
	body, err := updateBody(env, fl)
	if err != nil {
		t.Fatalf("updateBody: %v", err)
	}
	if body == nil {
		t.Fatal("updateBody returned no description for a --body-file")
	}
	if *body != "line one\nline two\n" {
		t.Errorf("updateBody = %q, want the file text as the description", *body)
	}
	if !slices.Equal(read, []string{"body.md"}) {
		t.Errorf("files read = %q, want body.md once", read)
	}
}

// TestUpdateBodyFileRefusesBeforeAnyWrite: a --body-file that names a second
// description, stdin, an unreadable file or a blank file is refused with its
// own message. The conflict and stdin refusals read no file at all.
func TestUpdateBodyFileRefusesBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		argv  []string
		data  string
		err   error
		reads bool
		want  string
	}{
		{
			name: "--description with --body-file",
			argv: []string{"update", "--body-file", "body.md", "--description", "x", "fx-1"},
			want: "cannot specify both --body-file and --description/--body/--message",
		},
		{
			name: "-d with --body-file",
			argv: []string{"update", "--body-file", "body.md", "-d", "x", "fx-1"},
			want: "cannot specify both --body-file and --description/--body/--message",
		},
		{
			name: "stdin is refused by name",
			argv: []string{"update", "--body-file", "-", "fx-1"},
			want: "--body-file - reads stdin",
		},
		{
			name:  "an unreadable file names its path",
			argv:  []string{"update", "--body-file", "body.md", "fx-1"},
			err:   errors.New("permission denied"),
			reads: true,
			want:  "reading the description file body.md: permission denied",
		},
		{
			name:  "a blank file",
			argv:  []string{"update", "--body-file", "body.md", "fx-1"},
			data:  " \n\t",
			reads: true,
			want:  "refusing an empty --description for fx-1: the value is empty or whitespace-only",
		},
		{
			name:  "a blank file names every id",
			argv:  []string{"update", "--body-file", "body.md", "fx-1", "fx-2"},
			data:  "  ",
			reads: true,
			want:  "refusing an empty --description for fx-1, fx-2: the value",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fl, err := parseReadArgs("update", tc.argv)
			if err != nil {
				t.Fatalf("parseReadArgs(%v): %v", tc.argv, err)
			}
			read := false
			env := Env{ReadFile: func(string) ([]byte, error) {
				read = true
				return []byte(tc.data), tc.err
			}}
			body, err := updateBody(env, fl)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("updateBody(%v) = %v, want a refusal naming %q", tc.argv, err, tc.want)
			}
			if body != nil {
				t.Errorf("updateBody(%v) returned description %q with its refusal", tc.argv, *body)
			}
			if read != tc.reads {
				t.Errorf("updateBody(%v) read a file = %v, want %v", tc.argv, read, tc.reads)
			}
		})
	}
}

// TestHandlersUpdateReadsTheBodyFileThroughTheSeam: update --body-file writes the
// description read through Env.ReadFile, and the store's read-back carries it,
// so the handler's call site is what sets the description.
func TestHandlersUpdateReadsTheBodyFileThroughTheSeam(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	env, stdout, stderr := fixtureEnv(t, town, fixture, []string{"update", "--json", "--body-file", "body.md", "fx-1"})
	env.ReadFile = func(string) ([]byte, error) { return []byte("from the file"), nil }
	if code := Main(env); code != 0 {
		t.Fatalf("update --body-file: exit code is %d, want 0; stderr = %q", code, stderr.String())
	}
	var answer bdShowAnswer
	if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil {
		t.Fatalf("update --body-file: stdout %q is not an envelope: %v", stdout.String(), err)
	}
	if len(answer.Data) != 1 || answer.Data[0].Description != "from the file" {
		t.Errorf("update --body-file: data = %+v, want fx-1 read back with the file's description", answer.Data)
	}
}

// TestShimReadsBodyFromStdin: a tracker rig reads --body-file - and comments
// add -f - from Env.Stdin, writes the text read, and refuses a blank body, a
// read error or one over maxStdinBytes before any write.
func TestShimReadsBodyFromStdin(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	const text = "body from stdin\nsecond line"
	tests := []struct {
		name      string
		argv      []string
		stdin     io.Reader
		wantTitle string
		want      string
		wantErr   string
	}{
		{name: "update --body-file -", argv: []string{"update", "--json", "--body-file", "-", "fx-1"}, stdin: strings.NewReader(text), wantTitle: "fixture bead one", want: text},
		{name: "create --body-file -", argv: []string{"create", "--json", "--title", "spec-created", "--body-file", "-"}, stdin: strings.NewReader(text), wantTitle: "spec-created", want: text},
		{name: "comments add -f -", argv: []string{"comments", "add", "--author", "fixture", "-f", "-", "fx-2"}, stdin: strings.NewReader(text), want: text},
		{name: "update refuses a blank body", argv: []string{"update", "--json", "--body-file", "-", "fx-1"}, stdin: strings.NewReader(" \n\t"), wantErr: "refusing an empty --description for fx-1"},
		{name: "create refuses a blank body", argv: []string{"create", "--json", "--title", "spec-created", "--body-file", "-"}, stdin: strings.NewReader("\n"), wantErr: "refusing an empty --body-file description"},
		{name: "comments add refuses a blank body", argv: []string{"comments", "add", "--author", "fixture", "-f", "-", "fx-2"}, stdin: strings.NewReader("  "), wantErr: "comment text cannot be empty"},
		{name: "a body over the cap", argv: []string{"update", "--json", "--body-file", "-", "fx-1"}, stdin: strings.NewReader(strings.Repeat("x", maxStdinBytes+1)), wantErr: "stdin is over"},
		{name: "a stdin read error", argv: []string{"comments", "add", "--author", "fixture", "-f", "-", "fx-2"}, stdin: iotest.ErrReader(errors.New("broken pipe")), wantErr: "reading stdin: broken pipe"},
		{name: "no stdin wired", argv: []string{"comments", "add", "--author", "fixture", "-f", "-", "fx-2"}, wantErr: "stdin is not wired"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, stdout, stderr, st := fixtureEnvWithStore(t, town, fixture, tc.argv)
			env.Stdin = tc.stdin
			env = withActors(env, map[string]string{"BD_ACTOR": "fixture"})
			if tc.wantErr != "" {
				// With no tracker endpoint a refusal that came after the store
				// was opened would name TRACKER_URL instead of the refusal.
				inner := env.Getenv
				env.Getenv = func(name string) string {
					if name == "TRACKER_URL" {
						return ""
					}
					return inner(name)
				}
			}
			code := Main(env)
			if tc.wantErr != "" {
				if code != 1 {
					t.Fatalf("exit code is %d, want 1 (stderr %q)", code, stderr.String())
				}
				if !strings.Contains(stderr.String(), tc.wantErr) {
					t.Errorf("stderr = %q, want it to name %q", stderr.String(), tc.wantErr)
				}
				if stdout.Len() != 0 {
					t.Errorf("stdout = %q, want nothing before a refusal", stdout.String())
				}
				return
			}
			if code != 0 {
				t.Fatalf("exit code is %d, want 0 (stderr %q)", code, stderr.String())
			}
			if tc.wantTitle == "" {
				after, err := st.Comments(t.Context(), "fx-2")
				if err != nil || len(after) != 1 || after[0].Text != tc.want {
					t.Fatalf("comments on fx-2 = %+v, %v; want one comment holding %q", after, err, tc.want)
				}
				return
			}
			page, err := st.ListIssues(t.Context(), api.ListFilter{})
			if err != nil {
				t.Fatalf("listing the issues after the write: %v", err)
			}
			for _, is := range page.Issues {
				if is.Title == tc.wantTitle && is.Description == tc.want {
					return
				}
			}
			t.Errorf("no issue titled %q holds the stdin text %q", tc.wantTitle, tc.want)
		})
	}
}

// TestCloseIssuesExitsZeroOnAPartialClose: bd closes every id it can and exits
// 0 when some of a batch closed, naming the ids it did not close.
func TestCloseIssuesExitsZeroOnAPartialClose(t *testing.T) {
	t.Parallel()
	bound := "fx-1 depends on fx-2"
	st := stubWriteStore{close: func(_ string, _ ...string) error {
		return &beads.PartialCloseError{Closed: []string{"fx-1"}, NotClosed: []string{"fx-2"}, Err: errors.New(bound)}
	}}
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	env := Env{Args: []string{"close"}, Stdout: stdout, Stderr: stderr}
	if code := closeIssues(env, st, []string{"fx-1", "fx-2"}, "fixture-close"); code != 0 {
		t.Errorf("partial close: exit code is %d, want bd's 0", code)
	}
	if want := "✓ Closed fx-1: fixture-close\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	if !strings.Contains(stderr.String(), "fx-2") || !strings.Contains(stderr.String(), bound) {
		t.Errorf("stderr = %q, want it to name the id that stayed open and why", stderr.String())
	}
}

// TestCloseIssuesReportsARefusalWhenTheAnswerCannotBeWritten: a partial close
// whose answer stream refuses the write still names the ids that stayed open
// and why, and exits 1 rather than reporting a write that did not happen.
func TestCloseIssuesReportsARefusalWhenTheAnswerCannotBeWritten(t *testing.T) {
	t.Parallel()
	bound := "fx-1 depends on fx-2"
	st := stubWriteStore{close: func(_ string, _ ...string) error {
		return &beads.PartialCloseError{Closed: []string{"fx-1"}, NotClosed: []string{"fx-2"}, Err: errors.New(bound)}
	}}
	env, stderr := writeEnv(failingWriter{})
	if code := closeIssues(env, st, []string{"fx-1", "fx-2"}, "fixture-close"); code != 1 {
		t.Errorf("partial close with an unwritable answer: exit code is %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "fx-2") || !strings.Contains(stderr.String(), bound) {
		t.Errorf("stderr = %q, want it to name the id that stayed open and why", stderr.String())
	}
}

// TestCloseIssuesAnswersBdsExitCodes: a batch where nothing closed is a
// failure, and a guard that did not hold is bd's guard exit code.
func TestCloseIssuesAnswersBdsExitCodes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		code int
		want string
	}{
		{name: "every id refused", err: api.Conflict("fx-1 has an open child"), code: bdFailureExit, want: "fx-1"},
		{name: "a guard that did not hold", err: api.GuardFailed("fx-1 has status open"), code: bdGuardExit, want: "guard_failed"},
		{name: "a partial close that closed nothing", err: &beads.PartialCloseError{NotClosed: []string{"fx-1"}}, code: bdFailureExit, want: "close refused"},
		{name: "a partial close carrying a guard", err: &beads.PartialCloseError{NotClosed: []string{"fx-1"}, Err: api.GuardFailed("fx-1 is held")}, code: bdGuardExit, want: "guard_failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := stubWriteStore{close: func(_ string, _ ...string) error { return tc.err }}
			env, stderr := writeEnv(&bytes.Buffer{})
			code := closeIssues(env, st, []string{"fx-1"}, "done")
			if code != tc.code {
				t.Errorf("exit code is %d, want %d", code, tc.code)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("stderr = %q, want it to hold %q", stderr.String(), tc.want)
			}
		})
	}
}

// TestReopenIssuesLeavesAnOpenBeadAlone: bd reports nothing for a bead that is
// already open (the recorded golden), and reopens one that is not.
func TestReopenIssuesLeavesAnOpenBeadAlone(t *testing.T) {
	t.Parallel()
	updates := 0
	st := stubWriteStore{
		show: func(id string) (*beads.Issue, error) {
			return &beads.Issue{ID: id, Status: map[string]string{"fx-open": "open", "fx-closed": "closed"}[id]}, nil
		},
		update: func(string, beads.UpdateOptions) error { updates++; return nil },
	}
	stdout := &bytes.Buffer{}
	env := Env{Stdout: stdout, Stderr: &bytes.Buffer{}}
	if code := reopenIssues(env, st, []string{"fx-open", "fx-closed"}); code != 0 {
		t.Fatalf("reopen: exit code is %d, want 0", code)
	}
	if updates != 1 {
		t.Errorf("reopen wrote %d times, want one write for the closed bead only", updates)
	}
	if want := "✓ Reopened fx-closed\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
}

// TestReopenIssuesAnswersBdsExitCodes: a reopen bd cannot make is a failure.
func TestReopenIssuesAnswersBdsExitCodes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		st   writeStore
		code int
	}{
		{name: "an id the store does not hold", st: stubWriteStore{show: failsShow(beads.ErrNotFound)}, code: bdFailureExit},
		{name: "a write the store refuses", st: stubWriteStore{show: showIssue("fx-1", "closed"), update: failsUpdate(api.Conflict("fx-1 is held"))}, code: bdFailureExit},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, stderr := writeEnv(&bytes.Buffer{})
			if code := reopenIssues(env, tc.st, []string{"fx-1"}); code != tc.code {
				t.Errorf("exit code is %d, want %d", code, tc.code)
			}
			if stderr.Len() == 0 {
				t.Error("the refusal was not reported")
			}
		})
	}
}

// writeEnv is the process surface a write helper reads: the answer on stdout
// and the shim's own messages on stderr.
func writeEnv(stdout io.Writer) (Env, *bytes.Buffer) {
	stderr := &bytes.Buffer{}
	return Env{Stdout: stdout, Stderr: stderr}, stderr
}

// TestClaimIssuesTakesAnUnassignedBead: an open or in_progress bead nobody holds
// is claimed by one Update that carries in_progress, the caller, the status the
// bead was read with and an empty assignee guard. Were the guards dropped, a
// second claimant's write would land on a bead the first one took.
func TestClaimIssuesTakesAnUnassignedBead(t *testing.T) {
	t.Parallel()
	const caller = "town/crew/dipper"
	for _, status := range []string{"open", "in_progress"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			var writes int
			var got beads.UpdateOptions
			st := stubWriteStore{
				show: showIssue("fx-1", status),
				update: func(id string, opts beads.UpdateOptions) error {
					writes++
					got = opts
					if id != "fx-1" {
						t.Errorf("the store was written for %s, want fx-1", id)
					}
					return nil
				},
			}
			stdout := &bytes.Buffer{}
			env, stderr := writeEnv(stdout)
			if code := claimIssues(env, st, []string{"fx-1"}, caller); code != 0 {
				t.Errorf("exit code is %d, want 0; stderr = %q", code, stderr.String())
			}
			if writes != 1 {
				t.Fatalf("the store was written %d times, want one Update", writes)
			}
			if got.Status == nil || *got.Status != "in_progress" {
				t.Errorf("Status = %v, want in_progress", got.Status)
			}
			if got.Assignee == nil || *got.Assignee != caller {
				t.Errorf("Assignee = %v, want %s", got.Assignee, caller)
			}
			if got.IfStatus != status {
				t.Errorf("IfStatus = %q, want the status read, %q", got.IfStatus, status)
			}
			if got.IfAssignee == nil || *got.IfAssignee != "" {
				t.Errorf("IfAssignee = %v, want a pointer to the empty string: the bead was unassigned when read", got.IfAssignee)
			}
			if want := "✓ Updated issue: fx-1 — fixture bead one\n"; stdout.String() != want {
				t.Errorf("stdout = %q, want bd's line %q", stdout.String(), want)
			}
		})
	}
}

// TestClaimIssuesAnswersAnAssignedBead: a bead that has an assignee is answered
// by who holds it and the status it is in. The caller again on a bead it holds
// in progress is bd's idempotent success and writes nothing; the caller on an
// open bead it holds is one guarded write; another actor's bead is refused with
// bd's wording and bd's exit 1, and nothing is written; a closed bead is not
// claimable, whoever holds it.
func TestClaimIssuesAnswersAnAssignedBead(t *testing.T) {
	t.Parallel()
	const caller = "town/crew/dipper"
	const success = "✓ Updated issue: fx-1 — fixture bead one\n"
	const heldOpen = `issue already claimed: already assigned to "bob" — coordinate with the holder; if their claim is abandoned (crashed agent), lease expiry will surface it for bd reclaim`
	const notClaimable = "issue not claimable: status closed"
	tests := []struct {
		name     string
		assignee string
		caller   string
		status   string
		code     int
		writes   int
		stdout   string
		stderr   string
	}{
		{name: "the same caller again writes nothing", assignee: caller, status: "in_progress", code: 0, stdout: success},
		{name: "the same caller on an open bead it holds is one guarded write", assignee: caller, status: "open", code: 0, writes: 1, stdout: success},
		{name: "a dot-spelled holder re-claimed with a hyphen writes nothing", assignee: "gastown.mayor", caller: "gastown-mayor", status: "in_progress", code: 0, stdout: success},
		{name: "a hyphen-spelled holder re-claimed with an underscore writes nothing", assignee: "gastown-mayor", caller: "gastown_mayor", status: "in_progress", code: 0, stdout: success},
		{name: "a slash holder re-claimed as -- writes nothing", assignee: "gastown/mayor", caller: "gastown--mayor", status: "in_progress", code: 0, stdout: success},
		{name: "a collapsed run of dots re-claimed with an underscore writes nothing", assignee: "gastown..mayor", caller: "gastown_mayor", status: "in_progress", code: 0, stdout: success},
		{name: "an underscore-spelled holder re-claimed with a dot writes nothing", assignee: "gastown_mayor", caller: "gastown.mayor", status: "in_progress", code: 0, stdout: success},
		{name: "a dot-spelled holder's open bead is one guarded write on the stored spelling", assignee: "gastown.mayor", caller: "gastown-mayor", status: "open", code: 0, writes: 1, stdout: success},
		{name: "-- against __ is another actor, refused by name", assignee: "gastown--mayor", caller: "gastown__mayor", status: "in_progress", code: bdFailureExit, stderr: "issue already claimed by gastown--mayor"},
		{name: "a bare name is not its path form, refused by name", assignee: "seagull", caller: "town/crew/seagull", status: "in_progress", code: bdFailureExit, stderr: "issue already claimed by seagull"},
		{name: "another actor's bead in progress is refused by name", assignee: "bob", status: "in_progress", code: bdFailureExit, stderr: "issue already claimed by bob"},
		{name: "another actor's open bead is refused with the holder named", assignee: "bob", status: "open", code: bdFailureExit, stderr: heldOpen},
		{name: "another actor's closed bead is refused as held", assignee: "bob", status: "closed", code: bdFailureExit, stderr: "issue already claimed by bob"},
		{name: "a closed bead the caller holds is not claimable", assignee: caller, status: "closed", code: bdFailureExit, stderr: notClaimable},
		{name: "a closed bead nobody holds is not claimable", status: "closed", code: bdFailureExit, stderr: notClaimable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			who := caller
			if tc.caller != "" {
				who = tc.caller
			}
			var writes int
			var got beads.UpdateOptions
			st := stubWriteStore{
				show: func(id string) (*beads.Issue, error) {
					return &beads.Issue{ID: id, Title: "fixture bead one", Status: tc.status, Assignee: tc.assignee}, nil
				},
				update: func(_ string, opts beads.UpdateOptions) error {
					writes++
					got = opts
					return nil
				},
			}
			stdout := &bytes.Buffer{}
			env, stderr := writeEnv(stdout)
			if code := claimIssues(env, st, []string{"fx-1"}, who); code != tc.code {
				t.Errorf("exit code is %d, want %d; stderr = %q", code, tc.code, stderr.String())
			}
			if writes != tc.writes {
				t.Fatalf("the store was written %d times, want %d", writes, tc.writes)
			}
			if writes == 1 {
				if got.Status == nil || *got.Status != "in_progress" {
					t.Errorf("Status = %v, want in_progress", got.Status)
				}
				if got.Assignee == nil || *got.Assignee != who {
					t.Errorf("Assignee = %v, want the caller's spelling %s", got.Assignee, who)
				}
				if got.IfStatus != tc.status {
					t.Errorf("IfStatus = %q, want the status read, %q", got.IfStatus, tc.status)
				}
				if got.IfAssignee == nil || *got.IfAssignee != tc.assignee {
					t.Errorf("IfAssignee = %v, want a pointer to the stored %q: the store guards on the text it was read with", got.IfAssignee, tc.assignee)
				}
			}
			if stdout.String() != tc.stdout {
				t.Errorf("stdout = %q, want %q", stdout.String(), tc.stdout)
			}
			if tc.stderr == "" {
				if stderr.Len() != 0 {
					t.Errorf("stderr = %q, want none", stderr.String())
				}
			} else if !strings.Contains(stderr.String(), tc.stderr) {
				t.Errorf("stderr = %q, want it to hold %q", stderr.String(), tc.stderr)
			}
		})
	}
}

// TestSameActor pins bd's actorMatches as sameActor: the spellings bd treats as
// one actor match, the pairs it keeps apart do not match, and an empty name
// matches nothing but itself. canonicalActor is the form that decides it: a run of '.',
// '_' and '-' is one '_', except the run "--", which is '/'.
func TestSameActor(t *testing.T) {
	t.Parallel()
	pairs := []struct {
		a, b string
		want bool
	}{
		{"gastown.mayor", "gastown-mayor", true},
		{"gastown-mayor", "gastown_mayor", true},
		{"gastown/mayor", "gastown--mayor", true},
		{"gastown..mayor", "gastown_mayor", true},
		{"gastown--mayor", "gastown__mayor", false},
		{"gastown.mayor", "gastown.dog-3", false},
		{"seagull", "town/crew/seagull", false},
		{"", "x", false},
		{"x", "x", true},
	}
	for _, tc := range pairs {
		t.Run(tc.a+" against "+tc.b, func(t *testing.T) {
			t.Parallel()
			if got := sameActor(tc.a, tc.b); got != tc.want {
				t.Errorf("sameActor(%q, %q) = %t, want %t", tc.a, tc.b, got, tc.want)
			}
		})
	}
	canon := []struct {
		in, want string
	}{
		{"", ""},
		{"gastown.mayor", "gastown_mayor"},
		{"gastown__mayor", "gastown_mayor"},
		{"gastown--mayor", "gastown/mayor"},
		{"a--b--c", "a/b/c"},
		{"a---b", "a_b"},
		{"a-._b", "a_b"},
		{"seagull", "seagull"},
	}
	for _, tc := range canon {
		t.Run("canonical form of "+tc.in, func(t *testing.T) {
			t.Parallel()
			if got := canonicalActor(tc.in); got != tc.want {
				t.Errorf("canonicalActor(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestClaimIssuesExitsOneOnALostRace: when the guard does not hold at the
// write, another claimant won the bead first. Nothing is written and bd's
// refusal exit code, 1, is the answer.
func TestClaimIssuesExitsOneOnALostRace(t *testing.T) {
	t.Parallel()
	st := stubWriteStore{
		show:   showIssue("fx-1", "open"),
		update: failsUpdate(api.GuardFailed("fx-1 has status open")),
	}
	stdout := &bytes.Buffer{}
	env, stderr := writeEnv(stdout)
	if code := claimIssues(env, st, []string{"fx-1"}, "town/crew/dipper"); code != bdFailureExit {
		t.Errorf("exit code is %d, want bd's refusal exit %d", code, bdFailureExit)
	}
	if !strings.Contains(stderr.String(), "guard_failed") {
		t.Errorf("stderr = %q, want the guard failure it lost on", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want no answer for the bead it lost", stdout.String())
	}
}

// TestClaimIssuesRefusalsExitOne: a claim the store cannot show, a write refused
// for a reason that is not a guard, and a bead with no status are each refused
// with bd's exit 1, a message naming the bead, and no answer on stdout.
func TestClaimIssuesRefusalsExitOne(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		st   writeStore
	}{
		{name: "the store cannot show the bead", st: stubWriteStore{show: failsShow(beads.ErrNotFound)}},
		{name: "the write is refused for a reason that is not a guard", st: stubWriteStore{show: showIssue("fx-1", "open"), update: failsUpdate(api.Conflict("fx-1 is held"))}},
		{name: "the bead has no status", st: stubWriteStore{show: showIssue("fx-1", "")}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stdout := &bytes.Buffer{}
			env, stderr := writeEnv(stdout)
			if code := claimIssues(env, tc.st, []string{"fx-1"}, "town/crew/dipper"); code != bdFailureExit {
				t.Errorf("exit code is %d, want bd's refusal exit %d; stderr = %q", code, bdFailureExit, stderr.String())
			}
			if !strings.Contains(stderr.String(), "bdshim: update fx-1:") {
				t.Errorf("stderr = %q, want the refusal naming fx-1", stderr.String())
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want no answer for the refused bead", stdout.String())
			}
		})
	}
}

// TestClaimIssuesRefusesAnEmptyCallerBeforeAnyRead: with no BD_ACTOR or
// BEADS_ACTOR there is no one to assign the bead to, so the claim is refused
// before the store is read or written.
func TestClaimIssuesRefusesAnEmptyCallerBeforeAnyRead(t *testing.T) {
	t.Parallel()
	st := stubWriteStore{
		show: func(id string) (*beads.Issue, error) {
			t.Errorf("the store was read for %s with no caller", id)
			return showIssue("fx-1", "open")(id)
		},
		update: func(id string, _ beads.UpdateOptions) error {
			t.Errorf("the store was written for %s with no caller", id)
			return nil
		},
	}
	env, stderr := writeEnv(&bytes.Buffer{})
	if code := claimIssues(env, st, []string{"fx-1"}, ""); code != bdFailureExit {
		t.Errorf("exit code is %d, want %d", code, bdFailureExit)
	}
	if !strings.Contains(stderr.String(), "--claim needs an actor") {
		t.Errorf("stderr = %q, want it to name the missing actor", stderr.String())
	}
}

// TestClaimTakesItsCallerFromTheEnvironment: update --claim through Main takes
// its caller from BD_ACTOR, else BEADS_ACTOR, and with neither set refuses by
// name and writes nothing. Each row sets the two names as it says and answers
// every other name through the fixture's environment, so no real variable is read.
// fx-1 is open and unassigned in the fixture. The store the server serves is a
// claimRecorder: storetest.Fake refuses the Assignee a claim writes, so a success
// row asserts the one write the shim sent, and the refusal row reads fx-1 back.
func TestClaimTakesItsCallerFromTheEnvironment(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	argv := []string{"update", "--claim", "fx-1"}
	tests := []struct {
		name       string
		bdActor    string
		beadsActor string
		// assignee is the Assignee the one recorded write carries.
		assignee string
		// refusal is what stderr names when the row is refused; a row that
		// succeeds has no refusal and leaves stderr empty.
		refusal string
	}{
		{name: "BEADS_ACTOR alone is the caller", beadsActor: "town/crew/beads", assignee: "town/crew/beads"},
		{name: "BD_ACTOR wins when both are set", bdActor: "town/crew/dipper", beadsActor: "town/crew/beads", assignee: "town/crew/dipper"},
		{name: "neither set is refused and writes nothing", refusal: "--claim needs an actor"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var rec *claimRecorder
			env, stdout, stderr, st := fixtureEnvWithStoreOf(t, town, fixture, argv, func(s *fixtureStore) store.Store {
				rec = &claimRecorder{fixtureStore: s}
				return rec
			})
			inner := env.Getenv
			env.Getenv = func(name string) string {
				switch name {
				case "BD_ACTOR":
					return tc.bdActor
				case "BEADS_ACTOR":
					return tc.beadsActor
				}
				return inner(name)
			}
			code := Main(env)
			patches, guards := rec.writes()
			if tc.refusal != "" {
				if code != bdFailureExit {
					t.Fatalf("%v: exit code is %d, want %d (stderr %q)", argv, code, bdFailureExit, stderr.String())
				}
				if !strings.Contains(stderr.String(), tc.refusal) {
					t.Errorf("%v: stderr = %q, want it to name %q", argv, stderr.String(), tc.refusal)
				}
				if stdout.Len() != 0 {
					t.Errorf("%v: wrote %q, want nothing", argv, stdout.String())
				}
				if len(patches) != 0 {
					t.Errorf("%v: the store was written %d time(s), want none", argv, len(patches))
				}
				got, err := st.GetIssues(t.Context(), []string{"fx-1"})
				if err != nil {
					t.Fatalf("%v: reading fx-1 back: %v", argv, err)
				}
				is, ok := got["fx-1"]
				if !ok {
					t.Fatalf("%v: the store holds no bead fx-1", argv)
				}
				if is.Status != "open" || is.Assignee != "" {
					t.Errorf("%v: fx-1 is status %q assignee %q, want it unchanged (open, unassigned)", argv, is.Status, is.Assignee)
				}
				return
			}
			if code != 0 {
				t.Fatalf("%v: exit code is %d, want 0 (stderr %q)", argv, code, stderr.String())
			}
			if stderr.Len() != 0 {
				t.Errorf("%v: stderr = %q, want nothing on a success", argv, stderr.String())
			}
			if !strings.Contains(stdout.String(), "✓ Updated issue: fx-1") {
				t.Errorf("%v: answer = %q, want bd's update line for fx-1", argv, stdout.String())
			}
			if len(patches) != 1 {
				t.Fatalf("%v: the store was written %d time(s), want exactly one", argv, len(patches))
			}
			assignee, status := "", ""
			if patches[0].Assignee != nil {
				assignee = *patches[0].Assignee
			}
			if patches[0].Status != nil {
				status = *patches[0].Status
			}
			if assignee != tc.assignee {
				t.Errorf("%v: the write's assignee = %q, want %q", argv, assignee, tc.assignee)
			}
			if status != "in_progress" {
				t.Errorf("%v: the write's status = %q, want in_progress", argv, status)
			}
			if len(guards) != 1 || guards[0].IfStatus == nil || *guards[0].IfStatus != "open" {
				t.Errorf("%v: the write's guard = %+v, want it to hold the status fx-1 was read with (open)", argv, guards)
			}
		})
	}
}

// claimRecorder is the tracker store a claim row's server serves: the fixture's
// store, with UpdateIssue recording the patch and guard the shim sends and
// answering success without applying them. The fake refuses an Assignee patch
// (storetest's fakePatch), so the row asserts the caller the shim put in the write.
type claimRecorder struct {
	*fixtureStore
	mu      sync.Mutex
	patches []api.UpdatePatch
	guards  []api.Guard
}

// UpdateIssue records the write and reports it applied.
func (r *claimRecorder) UpdateIssue(_ context.Context, _ string, patch api.UpdatePatch, g api.Guard) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.patches = append(r.patches, patch)
	r.guards = append(r.guards, g)
	return nil
}

// writes returns a copy of every patch and guard UpdateIssue has recorded.
func (r *claimRecorder) writes() ([]api.UpdatePatch, []api.Guard) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.patches), slices.Clone(r.guards)
}

// stubWriteStore is a writeStore whose every method is the test's choice, so a
// refusal is driven without a tracker server. A method the test never expected
// to run fails the test rather than answering.
type stubWriteStore struct {
	stubReadStore
	create func(beads.CreateOptions) (*beads.Issue, error)
	show   func(string) (*beads.Issue, error)
	update func(string, beads.UpdateOptions) error
	close  func(string, ...string) error
}

func (s stubWriteStore) Create(opts beads.CreateOptions) (*beads.Issue, error) {
	if s.create == nil {
		panic("the handler created a bead the test did not expect")
	}
	return s.create(opts)
}

func (s stubWriteStore) Show(id string) (*beads.Issue, error) { return s.show(id) }

func (s stubWriteStore) Update(id string, opts beads.UpdateOptions) error {
	if s.update == nil {
		panic("the handler updated a bead the test did not expect")
	}
	return s.update(id, opts)
}

func (s stubWriteStore) CloseWithReason(reason string, ids ...string) error {
	if s.close == nil {
		panic("the handler closed beads the test did not expect")
	}
	return s.close(reason, ids...)
}

// showIssue answers one issue in status.
func showIssue(id, status string) func(string) (*beads.Issue, error) {
	return func(got string) (*beads.Issue, error) {
		if got != id {
			return nil, beads.ErrNotFound
		}
		return &beads.Issue{ID: id, Title: "fixture bead one", Status: status}, nil
	}
}

// failsShow is a read the store refuses.
func failsShow(err error) func(string) (*beads.Issue, error) {
	return func(string) (*beads.Issue, error) { return nil, err }
}

// statusUpdate is the update that sets status and nothing else.
func statusUpdate(status string) beads.UpdateOptions {
	return beads.UpdateOptions{Status: &status}
}

// stringPtr returns a pointer to s, for the UpdateOptions fields that take one.
func stringPtr(s string) *string { return &s }

// intPtr returns a pointer to n, for the UpdateOptions fields that take one.
func intPtr(n int) *int { return &n }

// allowsUpdate is a write the store accepts.
func allowsUpdate(string, beads.UpdateOptions) error { return nil }

// allowsClose is a close the store accepts.
func allowsClose(string, ...string) error { return nil }

// failsUpdate is a write the store refuses with err.
func failsUpdate(err error) func(string, beads.UpdateOptions) error {
	return func(string, beads.UpdateOptions) error { return err }
}

// refusesID is a write the store accepts except for id, which it refuses with err.
func refusesID(id string, err error) func(string, beads.UpdateOptions) error {
	return func(got string, _ beads.UpdateOptions) error {
		if got == id {
			return err
		}
		return nil
	}
}

// noComments is the comment read of a bead that has none.
func noComments(string) ([]beads.Comment, error) { return nil, nil }

// commentsRefuse is a comment read the store refuses for id with msg.
func commentsRefuse(id, msg string) func(string) ([]beads.Comment, error) {
	return func(got string) ([]beads.Comment, error) {
		if got == id {
			return nil, errors.New(msg)
		}
		return nil, nil
	}
}

// everyBead is a store that holds every bead it is asked for, each depending on
// fx-dep, so an update reads its bead before the write and reads it back after.
// update is the write and comments the comment read the read-back makes.
func everyBead(update func(string, beads.UpdateOptions) error, comments func(string) ([]beads.Comment, error)) stubWriteStore {
	return stubWriteStore{
		show: func(id string) (*beads.Issue, error) {
			return &beads.Issue{ID: id, Title: "fixture bead " + id, Status: "open"}, nil
		},
		update: update,
		stubReadStore: stubReadStore{
			showMultiple: func(ids []string) (map[string]*beads.Issue, error) {
				out := make(map[string]*beads.Issue, len(ids))
				for _, id := range ids {
					out[id] = &beads.Issue{
						ID: id, Title: "fixture bead " + id, Status: "in_progress",
						Dependencies: []beads.IssueDep{{ID: "fx-dep", DependencyType: "blocks"}},
					}
				}
				return out, nil
			},
			comments: comments,
		},
	}
}
