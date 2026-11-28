package land

import (
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/builtbinary"
)

// BinaryCheck refuses a range that adds an executable file, naming each one.
// builtbinary.Find reads a range's added files and skips testdata paths, since
// an executable can legitimately be checked in there; a path it names is one
// the landing refuses. An executable committed by mistake bloats every clone
// that keeps the branch and stays in its history, so the author rebuilds the
// branch instead: it is rework, not human work (gt-rbhdsc).
func BinaryCheck(g CommitReader, base, head string) (*Rejection, error) {
	found, err := builtbinary.Find(g, base, head)
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, nil
	}
	paths := make([]string, len(found))
	for i, path := range found {
		paths[i] = fmt.Sprintf("%q", NoteField(path))
	}
	return &Rejection{Kind: RejectPolicy, Rework: true,
		Reason: fmt.Sprintf("the branch adds executable file(s) %s; remove it from every commit of the branch (a new branch from the target with only the source changes), since a later deleting commit is not enough",
			strings.Join(paths, ", "))}, nil
}
