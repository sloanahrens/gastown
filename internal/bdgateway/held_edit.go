package bdgateway

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// heldBead is the status and assignee the held-edit check reads from a bead.
type heldBead struct{ Status, Assignee string }

var heldIDShape = regexp.MustCompile(`^[A-Za-z0-9]+-[A-Za-z0-9.]+$`)

// heldEditCheck returns the refusal for an operator-class text edit of a held
// bead, or "" to let the call run. A bead is held while hooked or in_progress
// with an assignee; the edit passes as the assignee or with --if-assignee=<assignee>.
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
	if class != TokenOperator || verb != "update" || !slices.ContainsFunc(argv[:end], isHeldTextFlag) {
		return ""
	}
	knowing := ""
	for _, tok := range argv {
		if v, ok := strings.CutPrefix(tok, "--if-assignee="); ok {
			knowing = v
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
			return fmt.Sprintf("bead %s is %s and held by %s: comment on it instead of editing its text; an edit passes as the assignee or with --if-assignee=%s, attached with = as one word (a separate --if-assignee <assignee> is not read as the guard)", id, b.Status, b.Assignee, b.Assignee)
		}
	}
	return ""
}

// isHeldTextFlag reports whether tok is a flag that sets bead text: -d with its
// value attached (-dx), or a text flag bare or as name=value.
func isHeldTextFlag(tok string) bool {
	if strings.HasPrefix(tok, "-d") && !strings.HasPrefix(tok, "--") {
		return true
	}
	switch name, _, _ := strings.Cut(tok, "="); name {
	case "--description", "--body-file", "--design", "--design-file", "--acceptance":
		return true
	}
	return false
}
