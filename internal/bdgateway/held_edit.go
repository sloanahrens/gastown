package bdgateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// heldBead is the status and assignee the held-edit check reads from a bead.
type heldBead struct{ Status, Assignee string }

var heldIDShape = regexp.MustCompile(`^[A-Za-z0-9]+-[A-Za-z0-9.]+$`)

// heldCrewActorPrefix is the actor prefix of a crew session's bd call.
const heldCrewActorPrefix = "town/crew/"

// heldEditCheck returns the refusal for a text edit of a held bead, or "" to let
// the call run. A bead is held while hooked or in_progress with an assignee; the
// edit passes as the assignee or with --if-assignee=<assignee> or --if-assignee <assignee>.
//
// The actor is the key, not the token class: every Mac session's bd reaches the
// gateway through gt-wrap with the daemon token, so the class cannot tell a session
// from the daemon. The call log shows the daemon's writes name daemon or daemon/<part>
// and a session's name town/crew/<name>, so a call whose actor starts with
// heldCrewActorPrefix is guarded whatever its class. A call that is not operator
// class and names no crew session, such as the daemon's writes (daemon, daemon/<part>,
// or no actor) and a seat's, is not guarded and passes without a read. A crew
// session's gt bead update that sets text on a bead another actor holds is refused
// unless it goes through bd update with --if-assignee=<holder> or --if-assignee <holder>.
//
// This is an accident guard and not enforcement: the actor is self-declared (see
// CallActor), so a caller that names the assignee passes. A failed read lets the
// call through (fail-open), and logf records each one.
//
// Known limit: the ids are the argv words shaped like a bead id, so a non-id word
// that looks like one, such as the description word a-b, is read as an id. That
// costs one read, and the call is refused only if a bead of that id is held.
func heldEditCheck(verb string, argv []string, class TokenClass, actor string, read func(id string) (heldBead, error), logf func(string, ...any)) string {
	end := slices.Index(argv, "--")
	if end < 0 {
		end = len(argv)
	}
	if (class != TokenOperator && !strings.HasPrefix(actor, heldCrewActorPrefix)) || verb != "update" || !slices.ContainsFunc(argv[:end], isHeldTextFlag) {
		return ""
	}
	knowing := ""
	for i, tok := range argv {
		if v, ok := strings.CutPrefix(tok, "--if-assignee="); ok {
			knowing = v
		} else if tok == "--if-assignee" && i+1 < len(argv) {
			knowing = argv[i+1]
		}
	}
	for _, id := range argv {
		if !heldIDShape.MatchString(id) {
			continue
		}
		b, err := read(id)
		if err != nil {
			logf("heldedit: reading %s: %v; the edit is not checked", id, err)
			continue
		}
		if (b.Status == "hooked" || b.Status == "in_progress") && b.Assignee != "" && actor != b.Assignee && knowing != b.Assignee {
			return fmt.Sprintf("bead %s is %s and held by %s: comment on it instead of editing its text; an edit passes as the assignee or with --if-assignee=%s", id, b.Status, b.Assignee, b.Assignee)
		}
	}
	return ""
}

// isHeldTextFlag reports whether tok is a flag that sets bead text: -d or -m with
// its value attached (-dx, -mx), or a text flag bare or as name=value. --notes
// replaces the whole notes field, so it is a text flag; --append-notes removes
// nothing and is not one.
func isHeldTextFlag(tok string) bool {
	if (strings.HasPrefix(tok, "-d") || strings.HasPrefix(tok, "-m")) && !strings.HasPrefix(tok, "--") {
		return true
	}
	switch name, _, _ := strings.Cut(tok, "="); name {
	case "--description", "--body-file", "--body", "--message", "--description-file", "--design", "--design-file", "--acceptance", "--acceptance-criteria", "--notes", "--stdin":
		return true
	}
	return false
}

// parseHeldBead reads the status and assignee from bd show --json output. bd
// prints a JSON array whose first element is the bead, a bare bead object, or an
// envelope carrying both schema_version and data, whose data is either of those.
// An object with schema_version and no data is the bead itself. A missing or null
// assignee is empty.
func parseHeldBead(stdout []byte) (heldBead, error) {
	var v any
	if err := json.Unmarshal(stdout, &v); err != nil {
		return heldBead{}, errors.New("bd show output: not valid JSON")
	}
	if env, ok := v.(map[string]any); ok {
		_, hasVersion := env["schema_version"]
		data, hasData := env["data"]
		if hasVersion && hasData {
			v = data
		}
	}
	if list, ok := v.([]any); ok {
		if len(list) == 0 {
			return heldBead{}, errors.New("bd show output: empty array, no bead")
		}
		v = list[0]
	}
	bead, ok := v.(map[string]any)
	if !ok {
		return heldBead{}, errors.New("bd show output: not a bead, an array of beads or a schema_version envelope around one")
	}
	status, err := beadString(bead, "status")
	if err != nil {
		return heldBead{}, err
	}
	assignee, err := beadString(bead, "assignee")
	if err != nil {
		return heldBead{}, err
	}
	return heldBead{Status: status, Assignee: assignee}, nil
}

// beadString reads a string field of a bead; a missing or null field is empty.
func beadString(bead map[string]any, key string) (string, error) {
	switch s := bead[key].(type) {
	case nil:
		return "", nil
	case string:
		return s, nil
	}
	return "", fmt.Errorf("bd show output: field %s is not a string", key)
}

// heldBeadReader returns the read the held-edit check uses: one bd show <id> --json
// through the gateway's runner, its stdout frames parsed. It is not logged as a call.
func (g *Gateway) heldBeadReader(ctx context.Context, req Request) func(id string) (heldBead, error) {
	return func(id string) (heldBead, error) {
		var buf bytes.Buffer
		show := Request{Argv: []string{"show", id, "--json"}, Env: req.Env, Rig: req.Rig, Cwd: req.Cwd, TimeoutMS: 10000}
		if err := g.runner.Exec(ctx, show, nil, &buf); err != nil {
			return heldBead{}, err
		}
		var stdout []byte
		for {
			f, err := ReadFrame(&buf)
			if err != nil {
				return heldBead{}, fmt.Errorf("bd show %s: %w", id, err)
			}
			switch f.Kind {
			case FrameStdout:
				stdout = append(stdout, f.Payload...)
			case FrameError:
				p, err := f.GatewayError()
				return heldBead{}, cmp.Or(err, fmt.Errorf("bd show %s: %s", id, p.Message))
			case FrameExit:
				status, err := f.ExitStatus()
				if err == nil && status == 0 {
					return parseHeldBead(stdout)
				}
				return heldBead{}, cmp.Or(err, fmt.Errorf("bd show %s: exit status %d", id, status))
			}
		}
	}
}
