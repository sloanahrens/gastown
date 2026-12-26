package beadsql

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// ErrNotInCatalog marks a statement whose shape no catalog constructor builds,
// so the gateway does not send it.
var ErrNotInCatalog = errors.New("beadsql: statement is not in the catalog")

// catalogExemplars is one Query per exported constructor in statements.go and
// events.go that returns a Query, built with representative arguments: each
// list constructor appears with lists of length one and two, and each table
// constructor with the tables the gateway's own tools pass. The guard
// TestEveryQueryConstructorHasACatalogExemplar fails when a constructor has no
// row here.
func catalogExemplars() []Query {
	return []Query{
		SchemaLevel(),
		ShowDatabases(),
		IssueCount(),
		TableProbe("events"),
		TableRowCount("gastown", "issues"),
		TableRowCount("gastown", "wisps"),
		RigHeads([]string{"gastown"}),
		RigHeads([]string{"gastown", "rigb"}),
		ChildStatuses("gt-1"),
		ChildStatuses("gt-1", "gt-2"),
		EphemeralIssues(),
		UnassignedInProgress(),
		InProgressByAge(),
		LabelPresent("gt-1", "merge-request"),
		CommentsOf([]string{"gt-1"}),
		CommentsOf([]string{"gt-1", "gt-2"}),
		AllWisps(),
		WispsWithLabels([]string{"merge-request"}),
		WispsWithLabels([]string{"merge-request", "gate"}),
		PreloadedBeads([]string{"merge-request"}, []string{"open"}),
		PreloadedBeads([]string{"merge-request", "gate"}, []string{"open", "in_progress"}),
		JournalHead(),
		JournalTail(7, 100),
		JournalTail(7, 0),
		ExternalMoleculesAttachedTo("gt-1"),
		RawDeps("gt-1", "up", ""),
		RawDeps("gt-1", "up", "blocks"),
		RawDeps("gt-1", "down", ""),
		RawDeps("gt-1", "down", "blocks"),
		BackupIssues("gastown", false, nil),
		BackupIssues("gastown", true, []string{"test"}),
		BackupIssues("gastown", true, []string{"test", "offlinebrew"}),
		BackupTable("gastown", "comments"),
		BackupTable("gastown", "config"),
		BackupTable("gastown", "dependencies"),
		BackupTable("gastown", "events"),
		BackupTable("gastown", "labels"),
		BackupTable("gastown", "metadata"),
		BackupEvents("gastown", ""),
		BackupEvents("gastown", "2026-12-22 10:00:00"),
		BackupEventsCut("gastown", ""),
		BackupEventsCut("gastown", "2026-12-22 10:00:00"),
		BackupEventIDs("gastown", ""),
		BackupEventIDs("gastown", "2026-12-22 10:00:00"),
		BackupEventsPage("gastown", "", "", 100),
		BackupEventsPage("gastown", "2026-12-22 10:00:00", "0c7d9e2a-5b1f-4e8a-9d3c-6a2b1f0e4d7c", 100),
		BackupEventsPageCut("gastown", "", "", 100),
		BackupEventsPageCut("gastown", "2026-12-22 10:00:00", "0c7d9e2a-5b1f-4e8a-9d3c-6a2b1f0e4d7c", 100),
		BackupEventsPageSizes("gastown", "", "", 100),
		BackupEventsPageSizes("gastown", "2026-12-22 10:00:00", "0c7d9e2a-5b1f-4e8a-9d3c-6a2b1f0e4d7c", 100),
		BackupEventsAfterCut("gastown", "", 100),
		BackupEventsAfterCut("gastown", "2026-12-22 10:00:00", 100),
		BackupEventsAfterSizes("gastown", "", 100),
		BackupEventsAfterSizes("gastown", "2026-12-22 10:00:00", 100),
		BackupEventsGroupCut("gastown", "2026-12-22 10:00:00", "", 100),
		BackupEventsGroupCut("gastown", "2026-12-22 10:00:00", "0c7d9e2a-5b1f-4e8a-9d3c-6a2b1f0e4d7c", 100),
		BackupEventsGroupSizes("gastown", "2026-12-22 10:00:00", "", 100),
		BackupEventsGroupSizes("gastown", "2026-12-22 10:00:00", "0c7d9e2a-5b1f-4e8a-9d3c-6a2b1f0e4d7c", 100),
		BackupEventsLast("gastown"),
		BackupEventsCountThrough("gastown", "2026-12-22 10:00:00", "0c7d9e2a-5b1f-4e8a-9d3c-6a2b1f0e4d7c"),
		BackupEventsCount("gastown"),
		BackupEventsColumns("gastown"),
		BackupRowCounts("gastown"),
	}
}

// catalogShapes builds the set of shapes once, from catalogExemplars.
var catalogShapes = sync.OnceValues(func() (map[string]bool, error) {
	return buildCatalog(catalogExemplars())
})

// buildCatalog inlines each exemplar and takes its shape. An exemplar that does
// not build, or whose shape Shape refuses, is an error: a broken catalog must
// refuse every statement, never admit one.
func buildCatalog(exemplars []Query) (map[string]bool, error) {
	shapes := make(map[string]bool, len(exemplars))
	for i, q := range exemplars {
		stmt, err := q.Inline()
		if err != nil {
			return nil, fmt.Errorf("beadsql: catalog exemplar %d does not build: %w", i, err)
		}
		shape, err := Shape(stmt)
		if err != nil {
			return nil, fmt.Errorf("beadsql: catalog exemplar %d has no shape: %w", i, err)
		}
		shapes[shape] = true
	}
	return shapes, nil
}

// rigHeadGroup matches one @@<database>_head AS <database>_head group of a
// RigHeads statement.
var rigHeadGroup = regexp.MustCompile(`@@([A-Za-z0-9_]+)_head AS [A-Za-z0-9_]+_head`)

// InCatalog returns nil when stmt has the shape of a statement one catalog
// constructor builds, or when stmt is RigHeads of the databases its @@ groups
// name. Otherwise it returns an error wrapping ErrNotInCatalog, which also
// carries Shape's error when Shape refuses stmt: a comment, a bare ?, an
// unterminated quote or an empty statement.
func InCatalog(stmt string) error {
	if admitRigHeads(stmt) {
		return nil
	}
	return admitShape(catalogShapes, stmt)
}

// admitRigHeads reports whether stmt is exactly RigHeads of the names in its
// @@<name>_head groups. Shape keeps a @@ variable name as a word, so a RigHeads
// statement over another database has no exemplar's shape: rebuilding it is the
// only way to admit it. A statement that reads other variables rebuilds to other
// text, and it is left to the shape check.
func admitRigHeads(stmt string) bool {
	if !strings.HasPrefix(stmt, "SELECT @@") {
		return false
	}
	var names []string
	for _, m := range rigHeadGroup.FindAllStringSubmatch(stmt, -1) {
		names = append(names, m[1])
	}
	rebuilt, err := RigHeads(names).Inline()
	return err == nil && rebuilt == stmt
}

// admitShape checks stmt against the shape set from shapes. A set that does not
// build refuses every statement, with the build's error wrapped under
// ErrNotInCatalog.
func admitShape(shapes func() (map[string]bool, error), stmt string) error {
	set, err := shapes()
	if err != nil {
		return fmt.Errorf("%w: the catalog does not build: %w", ErrNotInCatalog, err)
	}
	shape, err := Shape(stmt)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotInCatalog, err)
	}
	if !set[shape] {
		return fmt.Errorf("%w: %s", ErrNotInCatalog, shape)
	}
	return nil
}
