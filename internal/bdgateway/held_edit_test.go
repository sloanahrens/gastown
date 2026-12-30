package bdgateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"testing"
)

// TestHeldEditCheck: an operator text edit of a hooked or in_progress bead is refused
// unless the actor is its assignee or the call names it with --if-assignee (attached or
// as a separate word), and a
// failed read lets the call through with one log line. A daemon call, an update that
// edits no text, and a bead with no assignee pass; the daemon call and the no-text
// update never read the bead. A crew actor's text edit is guarded whatever the class.
func TestHeldEditCheck(t *testing.T) {
	t.Parallel()
	const refusal = "bead gt-abc1 is hooked and held by a: comment on it instead of editing its text; an edit passes as the assignee or with --if-assignee=a"
	const progRefusal = "bead gt-prog1 is in_progress and held by a: comment on it instead of editing its text; an edit passes as the assignee or with --if-assignee=a"
	const crewRefusal = "bead gt-crew1 is hooked and held by town/crew/a: comment on it instead of editing its text; an edit passes as the assignee or with --if-assignee=town/crew/a"
	tests := []struct {
		name, actor string
		argv        []string
		want        string
		wantLogs    []string
		class       TokenClass
		noRead      bool
	}{
		{"another actor", "b", []string{"update", "gt-abc1", "--description=x"}, refusal, nil, TokenOperator, false},
		{"the assignee", "a", []string{"update", "gt-abc1", "--description=x"}, "", nil, TokenOperator, false},
		{"a matching --if-assignee", "b", []string{"update", "gt-abc1", "--description=x", "--if-assignee=a"}, "", nil, TokenOperator, false},
		{"a matching two-word --if-assignee", "b", []string{"update", "gt-abc1", "--description=x", "--if-assignee", "a"}, "", nil, TokenOperator, false},
		{"a two-word --if-assignee naming another actor", "b", []string{"update", "gt-abc1", "--description=x", "--if-assignee", "c"}, refusal, nil, TokenOperator, false},
		{"--if-assignee as the last token", "b", []string{"update", "gt-abc1", "--description=x", "--if-assignee"}, refusal, nil, TokenOperator, false},
		{"attached -d", "b", []string{"update", "gt-abc1", "-dx"}, refusal, nil, TokenOperator, false},
		{"-m", "b", []string{"update", "gt-abc1", "-m", "x"}, refusal, nil, TokenOperator, false},
		{"attached -m", "b", []string{"update", "gt-abc1", "-mx"}, refusal, nil, TokenOperator, false},
		{"--message", "b", []string{"update", "gt-abc1", "--message=x"}, refusal, nil, TokenOperator, false},
		{"--body", "b", []string{"update", "gt-abc1", "--body=x"}, refusal, nil, TokenOperator, false},
		{"--description-file", "b", []string{"update", "gt-abc1", "--description-file=x"}, refusal, nil, TokenOperator, false},
		{"--stdin", "b", []string{"update", "gt-abc1", "--stdin"}, refusal, nil, TokenOperator, false},
		{"--acceptance-criteria", "b", []string{"update", "gt-abc1", "--acceptance-criteria=x"}, refusal, nil, TokenOperator, false},
		{"--notes replaces the notes field", "b", []string{"update", "gt-abc1", "--notes=x"}, refusal, nil, TokenOperator, false},
		{"--notes with the value as a separate word", "b", []string{"update", "gt-abc1", "--notes", "x"}, refusal, nil, TokenOperator, false},
		{"the assignee's --notes", "a", []string{"update", "gt-abc1", "--notes=x"}, "", nil, TokenOperator, false},
		{"--append-notes removes nothing", "b", []string{"update", "gt-abc1", "--append-notes=x"}, "", nil, TokenOperator, true},
		{"the assignee with -m", "a", []string{"update", "gt-abc1", "-m", "x"}, "", nil, TokenOperator, false},
		{"a matching --if-assignee with -m", "b", []string{"update", "gt-abc1", "-m", "x", "--if-assignee=a"}, "", nil, TokenOperator, false},
		{"a read error", "b", []string{"update", "gt-zzz9", "--description=x"}, "", []string{"heldedit: reading gt-zzz9: not found; the edit is not checked"}, TokenOperator, false},
		{"an in_progress bead", "b", []string{"update", "gt-prog1", "--description=x"}, progRefusal, nil, TokenOperator, false},
		{"an open bead with no assignee", "b", []string{"update", "gt-open1", "--description=x"}, "", nil, TokenOperator, false},
		{"a daemon-class call", "b", []string{"update", "gt-abc1", "--description=x"}, "", nil, TokenDaemon, true},
		{"an update with no text flag", "b", []string{"update", "gt-abc1", "--status=open"}, "", nil, TokenOperator, true},
		{"an in_progress bead with no assignee", "b", []string{"update", "gt-idle1", "--description=x"}, "", nil, TokenOperator, false},
		{"a hooked bead with no assignee", "b", []string{"update", "gt-idle2", "--description=x"}, "", nil, TokenOperator, false},
		{"--body-file=- on a hooked bead", "b", []string{"update", "gt-abc1", "--body-file=-"}, refusal, nil, TokenOperator, false},
		{"a crew actor that is not the holder", "town/crew/b", []string{"update", "gt-crew1", "--description=x"}, crewRefusal, nil, TokenDaemon, false},
		{"the crew holder", "town/crew/a", []string{"update", "gt-crew1", "--description=x"}, "", nil, TokenDaemon, false},
		{"a crew actor with a matching --if-assignee", "town/crew/b", []string{"update", "gt-crew1", "--description=x", "--if-assignee=town/crew/a"}, "", nil, TokenDaemon, false},
		{"the daemon actor", "daemon", []string{"update", "gt-crew1", "--description=x"}, "", nil, TokenDaemon, true},
		{"a daemon sub-actor", "daemon/findings-filer", []string{"update", "gt-crew1", "--description=x"}, "", nil, TokenDaemon, true},
		{"an empty actor", "", []string{"update", "gt-crew1", "--description=x"}, "", nil, TokenDaemon, true},
		{"a polecat actor", "gastown/polecats/furiosa", []string{"update", "gt-crew1", "--description=x"}, "", nil, TokenDaemon, true},
		{"a crew re-claim with no text flag", "town/crew/b", []string{"update", "gt-crew1", "--status=in_progress", "--assignee=town/crew/b"}, "", nil, TokenDaemon, true},
	}
	beads := map[string]heldBead{
		"gt-crew1": {Status: "hooked", Assignee: "town/crew/a"},
		"gt-abc1":  {Status: "hooked", Assignee: "a"},
		"gt-prog1": {Status: "in_progress", Assignee: "a"},
		"gt-open1": {Status: "open"},
		"gt-idle1": {Status: "in_progress"},
		"gt-idle2": {Status: "hooked"},
	}
	read := func(id string) (heldBead, error) {
		b, ok := beads[id]
		if !ok {
			return heldBead{}, errors.New("not found")
		}
		return b, nil
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var logged []string
			logf := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
			reads := 0
			counted := func(id string) (heldBead, error) { reads++; return read(id) }
			got := heldEditCheck(tt.argv[0], tt.argv, tt.class, tt.actor, counted, logf)
			if got != tt.want || !slices.Equal(logged, tt.wantLogs) {
				t.Fatalf("heldEditCheck(%q, actor %q) = %q, logged %q; want %q and logged %q", tt.argv, tt.actor, got, logged, tt.want, tt.wantLogs)
			}
			if tt.noRead && reads > 0 {
				t.Fatalf("heldEditCheck(%q) read %d beads; want none", tt.argv, reads)
			}
		})
	}
}

// TestParseHeldBead: each shape bd show --json prints yields the bead's status and
// assignee, a missing assignee reads as empty, and a bad or non-string field is an error.
func TestParseHeldBead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, in string
		want     heldBead
		wantErr  bool
	}{
		{"an array", `[{"status":"hooked","assignee":"a"}]`, heldBead{"hooked", "a"}, false},
		{"a bare object", `{"status":"in_progress","assignee":"a"}`, heldBead{"in_progress", "a"}, false},
		{"a wrapped array", `{"schema_version":1,"data":[{"status":"hooked","assignee":"a"}]}`, heldBead{"hooked", "a"}, false},
		{"a wrapped object", `{"schema_version":1,"data":{"status":"hooked","assignee":"a"}}`, heldBead{"hooked", "a"}, false},
		{"no assignee", `[{"status":"open"}]`, heldBead{Status: "open"}, false},
		{"a plain object with schema_version and no data", `{"schema_version":1,"status":"hooked","assignee":"a"}`, heldBead{"hooked", "a"}, false},
		{"invalid JSON", `[{"status":`, heldBead{}, true},
		{"an empty array", `[]`, heldBead{}, true},
		{"a number", `42`, heldBead{}, true},
		{"a non-string status", `[{"status":5}]`, heldBead{}, true},
		{"a non-string assignee", `{"status":"hooked","assignee":5}`, heldBead{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseHeldBead([]byte(tt.in))
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseHeldBead(%s) error = %v; want error %t", tt.in, err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("parseHeldBead(%s) = %+v; want %+v", tt.in, got, tt.want)
			}
		})
	}
}

// framesRunner is a CallRunner stand-in: it records each request and writes the
// frames reply returns, or returns reply's error.
type framesRunner struct {
	calls []Request
	reply func(Request) ([]Frame, error)
}

func (r *framesRunner) Exec(_ context.Context, req Request, _ io.Reader, frames io.Writer) error {
	r.calls = append(r.calls, req)
	fs, err := r.reply(req)
	for _, f := range fs {
		if werr := WriteFrame(frames, f); werr != nil {
			return werr
		}
	}
	return err
}

// TestHeldBeadReader: the read sends show <id> --json with the call's env, rig and cwd,
// and returns the bead only for a clean exit; the other rows are errors.
func TestHeldBeadReader(t *testing.T) {
	t.Parallel()
	env := map[string]string{"BD_ACTOR": "a"}
	tests := []struct {
		name    string
		frames  []Frame
		err     error
		want    heldBead
		wantErr bool
	}{
		{"a clean read", []Frame{{Kind: FrameStdout, Payload: []byte(`[{"status":"hooked","assignee":"a"}]`)}, ExitFrame(0)}, nil, heldBead{"hooked", "a"}, false},
		{"a non-zero exit", []Frame{{Kind: FrameStdout, Payload: []byte(`[{"status":"hooked"}]`)}, ExitFrame(1)}, nil, heldBead{}, true},
		{"a gateway error frame", []Frame{{Kind: FrameError, Payload: []byte(`{"code":"held","message":"no"}`)}, ExitFrame(1)}, nil, heldBead{}, true},
		{"no exit frame", []Frame{{Kind: FrameStdout, Payload: []byte(`[]`)}}, nil, heldBead{}, true},
		{"stdout that is not a bead", []Frame{{Kind: FrameStdout, Payload: []byte("x")}, ExitFrame(0)}, nil, heldBead{}, true},
		{"a runner error", nil, errors.New("runner down"), heldBead{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := &framesRunner{reply: func(Request) ([]Frame, error) { return tt.frames, tt.err }}
			got, err := (&Gateway{runner: r}).heldBeadReader(context.Background(), Request{Env: env, Rig: "gastown", Cwd: "gastown"})("gt-abc1")
			want := []Request{{Argv: []string{"show", "gt-abc1", "--json"}, Env: env, Rig: "gastown", Cwd: "gastown", TimeoutMS: 10000}}
			if !reflect.DeepEqual(r.calls, want) || got != tt.want || (err != nil) != tt.wantErr {
				t.Fatalf("calls %+v, heldBeadReader = %+v, %v; want calls %+v, %+v, error %t", r.calls, got, err, want, tt.want, tt.wantErr)
			}
		})
	}
}
