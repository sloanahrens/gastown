package specdispatch

import (
	"fmt"
	"sort"
	"strings"
)

// pinnedDocWarnText is the WARN line a bead gets per document: the Go files its
// Constraints edit, the document that lists their call lines, and what to do. The
// test it names is the inventory test of docs/design/pod-engine.md, the
// document specPinnedBy reads into PinnedBy; the text does not derive a test
// name from doc, so a document another reader adds would need its own line
// (gt-g3axjd.1).
const pinnedDocWarnText = "Constraints edit %s, which %s lists call lines from, and do not name %s: name the document in Constraints and add `go test ./internal/podengine` to the Gate, or say the cited lines do not move."

// pinnedLinesStay is the Constraints phrase that says a bead edits a pinned
// file without moving the lines the document cites, so no warning is due.
const pinnedLinesStay = "cited lines do not move"

// pinnedDocWarnings returns one WARN line per document a bead earns when its
// Constraints edit a Go file whose call lines that document lists and the Constraints do
// not name the document. A reference-only path, a path no document pins, a nil
// tree, an error tree and a Constraints body that says the cited lines do not
// move get none. The warning is advice: the route and exit code are unchanged.
func pinnedDocWarnings(constraints string, tree *TargetTree) []string {
	if tree == nil || tree.Err != "" || len(tree.PinnedBy) == 0 {
		return nil
	}
	if strings.Contains(constraints, pinnedLinesStay) {
		return nil
	}
	edits := map[string][]string{}
	for _, p := range constraintFilePaths(constraints) {
		doc, ok := tree.PinnedBy[p]
		if !ok || !strings.HasSuffix(p, ".go") || referenceOnly(constraints, p) {
			continue
		}
		if strings.Contains(constraints, doc) {
			continue
		}
		edits[doc] = append(edits[doc], p)
	}
	docs := make([]string, 0, len(edits))
	for doc := range edits {
		docs = append(docs, doc)
	}
	sort.Strings(docs)
	var out []string
	for _, doc := range docs {
		out = append(out, fmt.Sprintf(pinnedDocWarnText, strings.Join(edits[doc], ", "), doc, doc))
	}
	return out
}
