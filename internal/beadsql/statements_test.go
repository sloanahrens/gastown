package beadsql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	sqle "github.com/dolthub/go-mysql-server"
	"github.com/dolthub/go-mysql-server/memory"
	gmssql "github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/types"
)

// TestDeclaredQueriesAreReadOnlyBdReads: every declared statement passes
// ReadOnly once its arguments are inlined, and reads a bd table.
func TestDeclaredQueriesAreReadOnlyBdReads(t *testing.T) {
	t.Parallel()
	for name, q := range map[string]Query{
		"SchemaLevel":                 SchemaLevel(),
		"IssueCount":                  IssueCount(),
		"TableRowCount":               TableRowCount("hq", "wisps"),
		"EphemeralIssues":             EphemeralIssues(),
		"UnassignedInProgress":        UnassignedInProgress(),
		"InProgressByAge":             InProgressByAge(),
		"LabelPresent":                LabelPresent("gt-1", "gt:agent"),
		"CommentsOf":                  CommentsOf([]string{"gt-1", "o'brien"}),
		"AllWisps":                    AllWisps(),
		"WispsWithLabels":             WispsWithLabels([]string{"gt:merge-request", "it's"}),
		"PreloadedBeads":              PreloadedBeads([]string{"gt:agent"}, []string{"open", "hooked"}),
		"PreloadedBeadsStatuses":      PreloadedBeads(nil, []string{"in_progress"}),
		"PreloadedBeadsWispsOnly":     PreloadedBeads(nil, nil),
		"ExternalMoleculesAttachedTo": ExternalMoleculesAttachedTo("gt-a_b"),
		"JournalHead":                 JournalHead(),
		"JournalTail":                 JournalTail(6, 2),
		"JournalTailUnbounded":        JournalTail(0, 0),
		"RawDepsDown":                 RawDeps("gt-1", "down", "tracks"),
		"RawDepsUp":                   RawDeps("gt-1", "up", ""),
		"BackupIssues":                BackupIssues("hq", false, nil),
		"BackupIssuesScrubbed":        BackupIssues("hq", true, []string{"testdb_"}),
		"BackupTable":                 BackupTable("hq", "labels"),
		"BackupEvents":                BackupEvents("hq", ""),
		"BackupEventsSince":           BackupEvents("hq", "2026-10-31 16:53:07"),
		"BackupEventsCut":             BackupEventsCut("hq", ""),
		"BackupEventsCutSince":        BackupEventsCut("hq", "2026-10-31 16:53:07"),
		"BackupEventIDs":              BackupEventIDs("hq", "2026-10-31 16:53:07"),
		"BackupEventsPage":            BackupEventsPage("hq", "", "", 100),
		"BackupEventsPageAfter":       BackupEventsPage("hq", "2026-10-31 16:53:07", "0f8fad5b-d9cb-469f-a165-70867728950e", 100),
		"BackupEventsPageCut":         BackupEventsPageCut("hq", "", "", 100),
		"PageCutAfter":                BackupEventsPageCut("hq", "2026-10-31 16:53:07", "0f8fad5b-d9cb-469f-a165-70867728950e", 100),
		"BackupEventsPageSizes":       BackupEventsPageSizes("hq", "", "", 100),
		"BackupEventsPageSizesAfter":  BackupEventsPageSizes("hq", "2026-10-31 16:53:07", "0f8fad5b-d9cb-469f-a165-70867728950e", 100),
		"BackupEventsLast":            BackupEventsLast("hq"),
		"BackupRowCounts":             BackupRowCounts("hq"),
	} {
		s, err := q.Inline()
		if err != nil {
			t.Errorf("%s: Inline: %v", name, err)
			continue
		}
		if !bdTableRead.MatchString(s) {
			t.Errorf("%s reads no bd table: %s", name, s)
		}
		args, err := q.BdArgs("--json")
		if err != nil || len(args) != 3 || args[0] != "sql" || args[1] != "--json" || args[2] != s {
			t.Errorf("%s: BdArgs = %q, %v", name, args, err)
		}
	}
	// TableProbe takes any table name; the probe of a missing one is how
	// callers learn it is missing.
	if s, err := TableProbe("nosuch").Inline(); err != nil || s != "SELECT 1 FROM `nosuch` LIMIT 1" {
		t.Errorf("TableProbe = %q, %v", s, err)
	}
}

func TestQueriesRefuseBadIdentifiers(t *testing.T) {
	t.Parallel()
	for name, q := range map[string]Query{
		"TableProbe":            TableProbe("x`; DROP TABLE issues"),
		"TableRowCount":         TableRowCount("hq`", "issues"),
		"BackupIssues":          BackupIssues("a b", true, nil),
		"BackupTable":           BackupTable("hq", "labels;"),
		"BackupEvents":          BackupEvents("hq; DROP TABLE events", ""),
		"BackupEventBound":      BackupEvents("hq", "2026-10-31' OR '1'='1"),
		"EventIDsDB":            BackupEventIDs("hq; DROP TABLE events", "2026-10-31 16:53:07"),
		"EventIDsBound":         BackupEventIDs("hq", "2026-10-31' OR '1'='1"),
		"BackupEventsPage":      BackupEventsPage("hq; DROP TABLE events", "", "", 10),
		"EventsPageBound":       BackupEventsPage("hq", "2026-10-31' OR '1'='1", "0f8fad5b-d9cb-469f-a165-70867728950e", 10),
		"BackupEventsPageSizes": BackupEventsPageSizes("hq; DROP TABLE events", "", "", 10),
		"EventsPageSizesBound":  BackupEventsPageSizes("hq", "2026-10-31' OR '1'='1", "0f8fad5b-d9cb-469f-a165-70867728950e", 10),
		"EventsCutDB":           BackupEventsCut("hq; DROP TABLE events", ""),
		"EventsCutBound":        BackupEventsCut("hq", "2026-10-31' OR '1'='1"),
		"BackupEventsLast":      BackupEventsLast("hq; DROP TABLE events"),
		"BackupRowCounts":       BackupRowCounts("hq; DROP TABLE events"),
		"BackupEventsColumns":   BackupEventsColumns("hq; DROP TABLE events"),
		// An empty list would build `IN ()`, which is not a statement, so it is
		// refused rather than sent.
		"CommentsOfNoIDs": CommentsOf(nil),
	} {
		if _, err := q.BdArgs(); err == nil {
			t.Errorf("%s: BdArgs accepted %s", name, q)
		}
		if _, err := (&DB{}).Query(context.Background(), q); err == nil {
			t.Errorf("%s: DB.Query accepted it", name)
		}
	}
}

// TestBackupEventsColumnsText: the column read names information_schema for the
// events table and passes ReadOnly. It reads no bd table, so it is not in
// TestDeclaredQueriesAreReadOnlyBdReads.
func TestBackupEventsColumnsText(t *testing.T) {
	t.Parallel()
	const want = "SELECT column_name AS name FROM information_schema.columns WHERE table_schema = 'gastown' AND table_name = 'events' ORDER BY ordinal_position"
	if got, err := BackupEventsColumns("gastown").Inline(); err != nil || got != want {
		t.Errorf("BackupEventsColumns = %q, %v; want %q", got, err, want)
	}
}

// TestCommentsOfQuotesItsIDs: an issue id is a value, not SQL text, so one
// holding a quote or a fragment is quoted as a literal and the statement still
// passes ReadOnly. created_at keeps the whole timestamp, sub-second digits
// included, in the RFC3339 UTC form bd's own comments read reports, which is
// what the scorecard parses and compares.
func TestCommentsOfQuotesItsIDs(t *testing.T) {
	t.Parallel()
	s, err := CommentsOf([]string{"gt-1", "x') OR ('1'='1", `rig\id`}).Inline()
	if err != nil {
		t.Fatalf("Inline: %v", err)
	}
	for _, want := range []string{
		`FROM issues i LEFT JOIN comments c ON c.issue_id = i.id WHERE i.id IN ('gt-1', 'x'') OR (''1''=''1', 'rig\\id')`,
		`COALESCE(DATE_FORMAT(c.created_at, '%Y-%m-%dT%H:%i:%s.%fZ'), '') AS created_at`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("CommentsOf lacks %q:\n%s", want, s)
		}
	}
}

// TestCommentsOfOrdersACommentsByCreatedAt runs CommentsOf's statement through
// an in-process MySQL-compatible engine, so the order is the engine's and not a
// reading of the SQL text. A bead's comments come back oldest first, so Label
// reads a stand-down or a refusal in the order it was written. The comments are
// written out of created_at order and interleaved across two beads: a read
// without the sort returns them in write order and fails.
func TestCommentsOfOrdersACommentsByCreatedAt(t *testing.T) {
	t.Parallel()
	ctx, engine := newCommentsTestEngine(t)
	mustExecComments(t, ctx, engine, "INSERT INTO issues (id) VALUES ('gt-1'), ('gt-2')")
	for _, c := range []struct{ id, issue, at, text string }{
		{"z9", "gt-1", "2026-11-07 12:03:00", "gt-1 second"},
		{"a1", "gt-2", "2026-11-07 12:04:00", "gt-2 second"},
		{"m5", "gt-1", "2026-11-07 12:01:00", "gt-1 first"},
		{"b2", "gt-2", "2026-11-07 12:02:00", "gt-2 first"},
	} {
		mustExecComments(t, ctx, engine, fmt.Sprintf(
			"INSERT INTO comments (id, issue_id, author, text, created_at) VALUES ('%s', '%s', 'furiosa', '%s', '%s')",
			c.id, c.issue, c.text, c.at))
	}
	s, err := CommentsOf([]string{"gt-1", "gt-2"}).Inline()
	if err != nil {
		t.Fatalf("Inline: %v", err)
	}
	_, iter, _, err := engine.Query(ctx, s)
	if err != nil {
		t.Fatalf("query %s: %v", s, err)
	}
	rows, err := gmssql.RowIterToRows(ctx, iter)
	if err != nil {
		t.Fatalf("draining: %v", err)
	}
	var got []string
	for _, row := range rows {
		got = append(got, fmt.Sprintf("%v:%v", row[0], row[4]))
	}
	want := []string{
		"gt-1:2026-11-07T12:01:00.000000Z",
		"gt-1:2026-11-07T12:03:00.000000Z",
		"gt-2:2026-11-07T12:02:00.000000Z",
		"gt-2:2026-11-07T12:04:00.000000Z",
	}
	if !slices.Equal(got, want) {
		t.Errorf("comments by bead, oldest first:\n got %q\nwant %q", got, want)
	}
}

// newCommentsTestEngine builds an in-memory engine with the issues and comments
// tables CommentsOf reads.
func newCommentsTestEngine(t *testing.T) (*gmssql.Context, *sqle.Engine) {
	t.Helper()
	db := memory.NewDatabase("commentstest")
	pro := memory.NewDBProvider(db)
	session := memory.NewSession(gmssql.NewBaseSession(), pro)
	ctx := gmssql.NewContext(context.Background(), gmssql.WithSession(session))
	ctx.SetCurrentDatabase("commentstest")

	db.AddTable("issues", memory.NewTable(ctx, db, "issues", gmssql.NewPrimaryKeySchema(gmssql.Schema{
		{Name: "id", Type: types.Text, Nullable: false, Source: "issues"},
	}), db.GetForeignKeyCollection()))

	db.AddTable("comments", memory.NewTable(ctx, db, "comments", gmssql.NewPrimaryKeySchema(gmssql.Schema{
		{Name: "id", Type: types.Text, Nullable: false, Source: "comments"},
		{Name: "issue_id", Type: types.Text, Nullable: false, Source: "comments"},
		{Name: "author", Type: types.Text, Nullable: true, Source: "comments"},
		{Name: "text", Type: types.Text, Nullable: true, Source: "comments"},
		{Name: "created_at", Type: types.Datetime, Nullable: false, Source: "comments"},
	}), db.GetForeignKeyCollection()))

	engine := sqle.NewDefault(pro)
	t.Cleanup(func() {
		if err := engine.Close(); err != nil {
			t.Errorf("closing test engine: %v", err)
		}
	})
	return ctx, engine
}

func mustExecComments(t *testing.T, ctx *gmssql.Context, engine *sqle.Engine, query string) {
	t.Helper()
	_, iter, _, err := engine.Query(ctx, query)
	if err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
	if _, err := gmssql.RowIterToRows(ctx, iter); err != nil {
		t.Fatalf("draining %q: %v", query, err)
	}
}

func TestQuoteEscapesSQLLiterals(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		values []string
		want   string
	}{
		{[]string{"mayor"}, `'mayor'`},
		{[]string{"o'brien"}, `'o''brien'`},
		{[]string{`rig\agent`}, `'rig\\agent'`},
		{[]string{`rig\`}, `'rig\\'`},
		{[]string{`rig/o\'malley`}, `'rig/o\\''malley'`},
		{[]string{"mayor/", `rig/o\'malley`}, `'mayor/', 'rig/o\\''malley'`},
	} {
		if got := quoteList(tt.values); got != tt.want {
			t.Errorf("quoteList(%q) = %s, want %s", tt.values, got, tt.want)
		}
	}
}

// The external-target match escapes _ with ! so it stays literal under LIKE.
func TestExternalTargetsMatchLiterally(t *testing.T) {
	t.Parallel()
	if s := ExternalMoleculesAttachedTo("gt-a_b").String(); !strings.Contains(s, "depends_on_external LIKE '%:gt-a!_b' ESCAPE '!'") {
		t.Errorf("ExternalMoleculesAttachedTo = %s", s)
	}
	if s := RawDeps("gt-a_b", "up", "").String(); !strings.Contains(s, "depends_on_external LIKE '%:gt-a!_b' ESCAPE '!'") {
		t.Errorf("RawDeps(up) = %s", s)
	}
}

func TestInlineBindsPlaceholdersOutsideQuotes(t *testing.T) {
	t.Parallel()
	q := Query{text: "SELECT id FROM issues WHERE title = '?' AND id = ? AND priority = ?", args: []any{"it's", 2}}
	if s, err := q.Inline(); err != nil || s != "SELECT id FROM issues WHERE title = '?' AND id = 'it''s' AND priority = 2" {
		t.Errorf("Inline = %q, %v", s, err)
	}
	for _, args := range [][]any{{"a"}, {"a", 1, "c"}, {"a", 1.5}} {
		if _, err := (Query{text: q.text, args: args}).Inline(); err == nil {
			t.Errorf("Inline with %v arguments succeeded", args)
		}
	}
	if _, err := (Query{text: "DELETE FROM issues"}).Inline(); !errors.Is(err, ErrNotReadOnly) {
		t.Errorf("Inline(DELETE) = %v, want ErrNotReadOnly", err)
	}
}

// TestPreloadReadCarriesItsDependencyArms covers gt-7dctf and gt-59p7e at the
// SQL layer: the one preload read is the wisps, their dependency rows, the
// issues and theirs, in a single statement. Each dependency arm tags itself
// dep_row = 1 and keys each row to its dependent, and it resolves targets the
// way bd does — the three typed target columns coalesced, against both the
// issues and wisps tables, so an external target this database does not hold
// drops out rather than reading as a blocker.
func TestPreloadReadCarriesItsDependencyArms(t *testing.T) {
	t.Parallel()
	s, err := PreloadedBeads([]string{"gt:agent"}, []string{"open"}).Inline()
	if err != nil {
		t.Fatalf("Inline: %v", err)
	}
	for _, want := range []string{
		// Both tables' rows are in the one statement, each tagged with the
		// table it came from: that tag is what tells them apart downstream.
		"FROM wisps w",
		quote(WispSrc) + " AS src",
		"FROM issues i",
		quote(IssueSrc) + " AS src",
		// A dependency arm asks for the dependencies of the rows the read
		// returned, not of its whole dependency table.
		"UNION ALL SELECT",
		"FROM wisp_dependencies d",
		"AND d.issue_id IN (SELECT id FROM wisps)",
		"FROM dependencies d",
		"AND d.issue_id IN (SELECT i2.id FROM issues i2 WHERE " +
			"i2.id IN (SELECT issue_id FROM labels WHERE label IN ('gt:agent')) OR i2.status IN ('open'))",
		// The issue rows keep `bd list`'s order, with the dependency rows
		// sorted after them by dep_row. A UNION takes one ORDER BY and it has
		// to be last, which is why this closes the read.
		"ORDER BY dep_row, priority, created_at, id",
		// The dependency rows are tagged and keyed to their dependent.
		"1 AS dep_row",
		"'' AS dep_issue_id",
		// Targets resolve the way bd resolves them, against both tables and
		// all three typed target columns, so a wisp target resolves and an
		// external target this database does not hold drops out.
		"COALESCE(d.depends_on_issue_id, d.depends_on_wisp_id, d.depends_on_external)",
		"LEFT JOIN issues ti ON",
		"LEFT JOIN wisps tw ON",
		"COALESCE(tw.status, ti.status)",
		"COALESCE(tw.close_reason, ti.close_reason)",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("PreloadedBeads lacks %q:\n%s", want, s)
		}
	}

	// The wisps arm must stay unfiltered by label and by status: bucketing the
	// wisp cache happens in Go, and the wisp snapshot reader runs type/ID
	// fallbacks over wisps a label join cannot see (gt-92zx). Labels and
	// statuses scope the issues arms alone, which is what lets one statement
	// answer for both tables.
	if wispArm := preloadArm(t, s, "FROM wisps w"); strings.Contains(wispArm, "WHERE") {
		t.Errorf("the wisps arm filters rows; only the issues arms may:\n%s", wispArm)
	}

	// A read with no dependency arms to line up with leaves the preload-only
	// columns out entirely, rather than carrying constants a caller could
	// mistake for "this row was read, and has no dependencies".
	if rowOnly, err := WispsWithLabels([]string{"gt:merge-request"}).Inline(); err != nil {
		t.Errorf("WispsWithLabels: Inline: %v", err)
	} else if strings.Contains(rowOnly, "dep_row") || strings.Contains(rowOnly, " AS src") {
		t.Errorf("WispsWithLabels carries preload-only columns:\n%s", rowOnly)
	}
}

// preloadArm is the UNION ALL arm of s that selects from table's rows, up to
// the next arm.
func preloadArm(t *testing.T, s, from string) string {
	t.Helper()
	start := strings.Index(s, from)
	if start < 0 {
		t.Fatalf("no arm selects %q:\n%s", from, s)
	}
	arm := s[start:]
	if end := strings.Index(arm, " UNION ALL "); end >= 0 {
		arm = arm[:end]
	}
	return arm
}

// TestPreloadUnionArmsAlignColumnForColumn: a UNION matches its arms by
// position, so a column a row arm selects and a dependency arm does not would
// shift every value after it — the row would decode as some other column, or
// the read would fail outright. Every arm is rendered from preloadColumns, and
// this is what says so out loud.
func TestPreloadUnionArmsAlignColumnForColumn(t *testing.T) {
	t.Parallel()
	rowHalf := strings.TrimPrefix(preloadRowSelect("i", "i.issue_type", IssueSrc, true), "SELECT ")
	depHalf := strings.TrimPrefix(preloadDependencyRows("dependencies", "SELECT id FROM issues", IssueSrc), "SELECT ")
	if got, want := selectFieldCount(t, depHalf), selectFieldCount(t, rowHalf); got != want {
		t.Errorf("dependency arm has %d columns, row arm has %d:\n%s\n%s", got, want, rowHalf, depHalf)
	}
	// The row arm carries its own value for every preload-only column the
	// dependency arm fills; without them the two would not line up at all.
	for _, c := range preloadColumns {
		if !c.preloadOnly {
			continue
		}
		expr := preloadSubstitute(c.row, "i", "i.issue_type", quote(IssueSrc))
		if !strings.Contains(rowHalf, expr) {
			t.Errorf("row arm lacks the preload-only column %q:\n%s", expr, rowHalf)
		}
	}
}

// TestPreloadFirstArmNamesEveryColumn: a UNION takes its output column names
// from its first arm — the wisps one — and internal/beads decodes the read by
// name. A column the first arm writes as a bare constant is therefore not just
// unnamed but actively misnamed: the issues' own column arrives under a name
// the decoder does not know and reads as zero. Every column of that arm is a
// table column, which keeps its name, or a constant carrying an alias.
func TestPreloadFirstArmNamesEveryColumn(t *testing.T) {
	t.Parallel()
	firstArm := strings.TrimPrefix(preloadRowSelect("w", "''", WispSrc, true), "SELECT ")
	for _, field := range selectFields(t, firstArm) {
		field = strings.TrimSpace(field)
		if strings.Contains(strings.ToUpper(field), " AS ") || strings.HasPrefix(field, "w.") {
			continue
		}
		t.Errorf("the first arm's column %q keeps no name the decoder knows; alias it:\n%s", field, firstArm)
	}
}

// TestTickEffRigHeadsQuery: RigHeads' statement reads four Dolt variables in
// one SELECT, passes ReadOnly, and carries a database name it cannot use as
// the query's error instead of sending it.
func TestTickEffRigHeadsQuery(t *testing.T) {
	t.Parallel()
	s, err := RigHeads([]string{"gt", "om"}).Inline()
	if err != nil {
		t.Fatalf("Inline: %v", err)
	}
	if got := strings.Count(s, "@@"); got != 4 || strings.Count(strings.ToUpper(s), "SELECT") != 1 {
		t.Errorf("RigHeads is not one SELECT of four variables:\n%s", s)
	}
	for _, want := range []string{
		"@@gt_head AS gt_head", "@@gt_working AS gt_working",
		"@@om_head AS om_head", "@@om_working AS om_working",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("RigHeads lacks %q:\n%s", want, s)
		}
	}
	if err := ReadOnly(s); err != nil {
		t.Errorf("ReadOnly: %v", err)
	}
	for _, tc := range []struct {
		name    string
		q       Query
		wantErr string
	}{
		{"unsafe name", RigHeads([]string{"gt", "x`; DROP TABLE issues"}), "invalid identifier"},
		{"dashed name", RigHeads([]string{"claude-beads"}), "cannot be named in a @@ variable"},
		{"duplicate name", RigHeads([]string{"gt", "om", "gt"}), "is named twice"},
		{"no database", RigHeads(nil), "needs at least one database"},
		{"too many", RigHeads(make([]string, RigHeadLimit+1)), "at most 32 databases"},
	} {
		if _, err := tc.q.Inline(); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: Inline = %v, want an error saying %q", tc.name, err, tc.wantErr)
		}
	}
}

// TestTickEffParseRigHeads: columns pair by name, not by position — the row
// interleaves the two databases, so positional pairing misattributes it — and
// a column that pairs with nothing is refused.
func TestTickEffParseRigHeads(t *testing.T) {
	t.Parallel()
	got, err := ParseRigHeads(
		[]string{"gt_head", "om_head", "gt_working", "om_working"},
		[]string{"g1", "o1", "g2", "o2"})
	if err != nil {
		t.Fatalf("ParseRigHeads: %v", err)
	}
	want := map[string]RigHash{"gt": {Head: "g1", Working: "g2"}, "om": {Head: "o1", Working: "o2"}}
	if len(got) != len(want) {
		t.Fatalf("ParseRigHeads read %d databases, want %d: %v", len(got), len(want), got)
	}
	for db, w := range want {
		if got[db] != w {
			t.Errorf("%s = %+v, want %+v", db, got[db], w)
		}
	}
	for _, tc := range []struct {
		name    string
		columns []string
		row     []string
		wantErr string
	}{
		{"head without working", []string{"gt_head", "om_head", "om_working"}, []string{"h1", "h2", "w2"}, "has no gt_working column"},
		{"working without head", []string{"gt_head", "gt_working", "om_working"}, []string{"h1", "w1", "w2"}, "has no om_head column"},
		{"unknown column", []string{"gt_head", "gt_working", "om_commit"}, []string{"h1", "w1", "h2"}, "is neither"},
		{"empty database name", []string{"_head", "_working"}, []string{"h", "w"}, "is neither"},
		{"read twice", []string{"gt_head", "gt_head", "gt_working"}, []string{"h1", "h2", "w1"}, "is read twice"},
		{"working read twice", []string{"gt_head", "gt_working", "gt_working"}, []string{"h1", "w1", "w2"}, "is read twice"},
		{"short row", []string{"gt_head", "gt_working"}, []string{"h1"}, "column names for"},
	} {
		if _, err := ParseRigHeads(tc.columns, tc.row); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: ParseRigHeads = %v, want an error saying %q", tc.name, err, tc.wantErr)
		}
	}
}

// TestTickEffChildStatusesQuery: ChildStatuses inlines both ids into one SELECT
// that passes ReadOnly; no ids, and one id over the limit, are refused.
func TestTickEffChildStatusesQuery(t *testing.T) {
	t.Parallel()
	s, err := ChildStatuses("gt-a", "gt-b").Inline()
	if err != nil {
		t.Fatalf("Inline: %v", err)
	}
	want := "SELECT p.id, c.id, c.status FROM issues p" +
		" LEFT JOIN dependencies d ON d.depends_on_issue_id = p.id AND d.type = 'parent-child'" +
		" LEFT JOIN issues c ON c.id = d.issue_id" +
		" WHERE p.id IN ('gt-a', 'gt-b')"
	if s != want {
		t.Errorf("ChildStatuses =\n%s\nwant\n%s", s, want)
	}
	if _, err := ChildStatuses().Inline(); err == nil {
		t.Error("no parent ids: Inline accepted the statement")
	}
	if _, err := ChildStatuses(make([]string, ChildStatusesLimit+1)...).Inline(); err == nil {
		t.Errorf("%d parent ids: Inline accepted the statement", ChildStatusesLimit+1)
	}
}

// TestTickEffChildStatusesAtTheLimit: exactly ChildStatusesLimit parents is
// accepted and inlines — the limit is the most a read may take, and a caller
// reading a full page must not be refused on the row that fills it.
func TestTickEffChildStatusesAtTheLimit(t *testing.T) {
	t.Parallel()
	ids := make([]string, ChildStatusesLimit)
	for i := range ids {
		ids[i] = fmt.Sprintf("gt-%d", i)
	}
	q := ChildStatuses(ids...)
	if _, err := q.Inline(); err != nil {
		t.Fatalf("ChildStatuses at exactly %d ids: Inline: %v", ChildStatusesLimit, err)
	}
	if got := strings.Count(q.text, "?"); got != ChildStatusesLimit {
		t.Errorf("statement has %d placeholders, want %d:\n%s", got, ChildStatusesLimit, q.text)
	}
}

// TestTickEffChildStatusesBindsItsArgs: DB.Query sends ChildStatuses with its
// ids bound by the driver — the statement keeps its placeholders and the values
// reach the driver as arguments in order, not inlined as SQL text.
func TestTickEffChildStatusesBindsItsArgs(t *testing.T) {
	t.Parallel()
	ids := []string{"gt-a", "gt-b"}
	rec := &boundArgs{}
	db := &DB{db: sql.OpenDB(rec)}
	defer db.Close()
	rows, err := db.Query(context.Background(), ChildStatuses(ids...))
	if err != nil {
		t.Fatalf("DB.Query: %v", err)
	}
	defer rows.Close()
	stmt, vals := rec.sql, rec.vals
	if !strings.Contains(stmt, "IN (?, ?)") {
		t.Errorf("statement reaching the driver lacks its placeholders:\n%s", stmt)
	}
	if len(vals) != len(ids) {
		t.Fatalf("%d bound args reaching the driver, want %d", len(vals), len(ids))
	}
	for i, id := range ids {
		if vals[i].Value != id {
			t.Errorf("arg %d = %v, want %q", i, vals[i].Value, id)
		}
	}
}

// boundArgs is a database/sql driver that records the statement and arguments
// the driver-bound path handed it, so a test can tell binding from inlining.
type boundArgs struct {
	sql  string
	vals []driver.NamedValue
}

func (b *boundArgs) Connect(context.Context) (driver.Conn, error) { return b, nil }
func (b *boundArgs) Driver() driver.Driver                        { return b }
func (b *boundArgs) Open(string) (driver.Conn, error)             { return b, nil }
func (b *boundArgs) Close() error                                 { return nil }
func (b *boundArgs) Begin() (driver.Tx, error)                    { return nil, errors.New("tx unsupported") }
func (b *boundArgs) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare unsupported")
}

func (b *boundArgs) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	b.sql, b.vals = query, args
	return &fakeRows{cols: []string{"p.id", "c.id", "c.status"}}, nil
}

// TestTickEffParseChildStatuses: a parent's rows collect under it, a row with
// empty child columns gives that parent an empty list rather than a missing
// entry, and a row under the read's three columns is refused.
func TestTickEffParseChildStatuses(t *testing.T) {
	t.Parallel()
	got, err := ParseChildStatuses([][]string{
		{"gt-a", "gt-a.1", "open"},
		{"gt-a", "gt-a.2", "closed"},
		{"gt-b", "", ""},
	})
	if err != nil {
		t.Fatalf("ParseChildStatuses: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("ParseChildStatuses read %d parents, want 2: %v", len(got), got)
	}
	wantA := []ChildStatus{{ID: "gt-a.1", Status: "open"}, {ID: "gt-a.2", Status: "closed"}}
	if !slices.Equal(got["gt-a"], wantA) {
		t.Errorf("gt-a = %#v, want %#v", got["gt-a"], wantA)
	}
	if got["gt-b"] == nil || len(got["gt-b"]) != 0 {
		t.Errorf("gt-b = %#v, want an empty non-nil list", got["gt-b"])
	}
	for _, tc := range []struct {
		name string
		rows [][]string
	}{
		{"two columns", [][]string{{"gt-a", "gt-a.1"}}},
		{"no columns", [][]string{{}}},
	} {
		if _, err := ParseChildStatuses(tc.rows); err == nil {
			t.Errorf("%s: ParseChildStatuses accepted the row", tc.name)
		}
	}
}

// selectFieldCount counts a SELECT list's fields.
func selectFieldCount(t *testing.T, selectList string) int {
	t.Helper()
	return len(selectFields(t, selectList))
}

// selectFields splits a SELECT list into its fields, ignoring the commas inside
// function calls and string literals.
func selectFields(t *testing.T, selectList string) []string {
	t.Helper()
	var fields []string
	depth, start := 0, 0
	for i := 0; i < len(selectList); i++ {
		switch selectList[i] {
		case '\'':
			for i++; i < len(selectList) && selectList[i] != '\''; i++ {
			}
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				fields = append(fields, selectList[start:i])
				start = i + 1
			}
		}
	}
	return append(fields, selectList[start:])
}

// TestBackupEventsReadsFromItsBoundary: the events export appends from the
// newest created_at it already holds, so the read is ordered created_at, id
// and bounded at that value; a bound that is not a timestamp is refused rather
// than sent as a literal Dolt would compare against nothing (gt-l7eeb).
func TestBackupEventsReadsFromItsBoundary(t *testing.T) {
	t.Parallel()
	text, err := BackupEvents("hq", "2026-10-31 16:53:07").Inline()
	if err != nil {
		t.Fatalf("Inline: %v", err)
	}
	for _, want := range []string{
		"SELECT * FROM `hq`.events",
		"created_at >= '2026-10-31 16:53:07'",
		"ORDER BY created_at, id",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("BackupEvents lacks %q:\n%s", want, text)
		}
	}

	whole, err := BackupEvents("hq", "").Inline()
	if err != nil {
		t.Fatalf("Inline (whole table): %v", err)
	}
	if strings.Contains(whole, "WHERE") {
		t.Errorf("the whole-table read is filtered:\n%s", whole)
	}
	if !strings.Contains(whole, "ORDER BY created_at, id") {
		t.Errorf("the whole-table read is not in the append's order:\n%s", whole)
	}

	if _, err := BackupEvents("hq", "yesterday").Inline(); err == nil {
		t.Error("a bound that is not a timestamp was sent to Dolt")
	}
}

// TestBackupEventIDsPinsItsTextAndRefusals: the events-behind count selects
// only id and created_at over BackupEvents's window, unsorted, and refuses a
// bad database name and bound.
func TestBackupEventIDsPinsItsTextAndRefusals(t *testing.T) {
	t.Parallel()
	text, err := BackupEventIDs("hq", "2026-10-31 16:53:07").Inline()
	if err != nil {
		t.Fatalf("Inline: %v", err)
	}
	if want := "SELECT id, created_at FROM `hq`.events WHERE created_at >= '2026-10-31 16:53:07'"; text != want {
		t.Errorf("BackupEventIDs = %q; want %q", text, want)
	}
	for _, tc := range []struct {
		name    string
		q       Query
		wantErr string
	}{
		{"bad database name", BackupEventIDs("hq; DROP TABLE events", "2026-10-31 16:53:07"), "invalid identifier"},
		{"bad bound", BackupEventIDs("hq", "2026-10-31' OR '1'='1"), "invalid events bound"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := tc.q.Inline(); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("Inline = %v; want an error containing %q", err, tc.wantErr)
			}
		})
	}
}

// cutSelectList is the cut select list the backup's cut reads render.
const cutSelectList = "id, issue_id, event_type, actor, created_at, comment, LEFT(old_value, 8193) AS old_value, IF(LENGTH(old_value) > 8192, LENGTH(old_value), NULL) AS old_value_bytes, LEFT(new_value, 8193) AS new_value, IF(LENGTH(new_value) > 8192, LENGTH(new_value), NULL) AS new_value_bytes"

// TestBackupEventsPageKeysetText: a page after a row takes the rows that sort
// after its (created_at, id), in the append's order and bounded at limit; the
// first page has no bound at all (gt-974eod); BackupEventsLast reads one row,
// newest first, without the value columns (gt-a3u70d); the cut pages select
// the cut list.
func TestBackupEventsPageKeysetText(t *testing.T) {
	t.Parallel()
	const ts = "2026-11-24 21:37:45"
	const id = "0f8fad5b-d9cb-469f-a165-70867728950e"
	const keyset = "created_at >= '" + ts + "' AND (created_at > '" + ts + "' OR (created_at = '" + ts + "' AND id > '" + id + "'))"
	const afterRow = "SELECT * FROM `gt`.events WHERE " + keyset + " ORDER BY created_at, id LIMIT 500"
	const sizesAfterRow = "SELECT id, created_at, COALESCE(LENGTH(old_value),0) + COALESCE(LENGTH(new_value),0) + COALESCE(LENGTH(comment),0) AS value_bytes FROM `gt`.events WHERE " + keyset + " ORDER BY created_at, id LIMIT 500"
	const cutAfterRow = "SELECT " + cutSelectList + " FROM `gt`.events WHERE " + keyset + " ORDER BY created_at, id LIMIT 500"
	for _, tc := range []struct {
		name, after, afterID string
		limit                int
		sizes, cut, last     bool
		want                 string
	}{
		{name: "first page", limit: 500, want: "SELECT * FROM `gt`.events ORDER BY created_at, id LIMIT 500"},
		{name: "after a row", after: ts, afterID: id, limit: 500, want: afterRow},
		{name: "sizes first page", limit: 500, sizes: true, want: "SELECT id, created_at, COALESCE(LENGTH(old_value),0) + COALESCE(LENGTH(new_value),0) + COALESCE(LENGTH(comment),0) AS value_bytes FROM `gt`.events ORDER BY created_at, id LIMIT 500"},
		{name: "sizes after a row", after: ts, afterID: id, limit: 500, sizes: true, want: sizesAfterRow},
		{name: "cut first page", limit: 500, cut: true, want: "SELECT " + cutSelectList + " FROM `gt`.events ORDER BY created_at, id LIMIT 500"},
		{name: "cut after a row", after: ts, afterID: id, limit: 500, cut: true, want: cutAfterRow},
		{name: "last row", last: true, want: "SELECT id, created_at FROM `gt`.events ORDER BY created_at DESC, id DESC LIMIT 1"},
	} {
		var got string
		var err error
		if tc.last {
			got, err = BackupEventsLast("gt").Inline()
		} else {
			page := BackupEventsPage
			if tc.sizes {
				page = BackupEventsPageSizes
			} else if tc.cut {
				page = BackupEventsPageCut
			}
			got, err = page("gt", tc.after, tc.afterID, tc.limit).Inline()
		}
		if err != nil {
			t.Fatalf("%s: Inline: %v", tc.name, err)
		}
		if got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, tc.want)
		}
	}
}

// TestBackupEventsCutSelectsItsText pins BackupEventsCut's statement: the cut
// select list, ordered and bounded as BackupEvents orders and bounds it.
func TestBackupEventsCutSelectsItsText(t *testing.T) {
	t.Parallel()
	got, err := BackupEventsCut("gt", "2026-11-24 21:37:45").Inline()
	want := "SELECT " + cutSelectList + " FROM `gt`.events WHERE created_at >= '2026-11-24 21:37:45' ORDER BY created_at, id"
	if err != nil || got != want {
		t.Errorf("BackupEventsCut = %s, %v; want %s", got, err, want)
	}
}

// TestBackupEventsCountThrough: the count covers every row through the keyset
// cursor, refuses every unusable database, timestamp or id, and is admitted by
// the catalog over another cursor.
func TestBackupEventsCountThrough(t *testing.T) {
	t.Parallel()
	const ts = "2026-11-24 21:37:45"
	const id = "0f8fad5b-d9cb-469f-a165-70867728950e"
	got, err := BackupEventsCountThrough("gt", ts, id).Inline()
	want := "SELECT COUNT(*) AS n FROM `gt`.events WHERE created_at < '" + ts + "' OR (created_at = '" + ts + "' AND id <= '" + id + "')"
	if err != nil || got != want {
		t.Errorf("BackupEventsCountThrough = %q, %v; want %q", got, err, want)
	}
	other, err := BackupEventsCountThrough("rigb", "2026-01-02 03:04:05", "0c7d9e2a-5b1f-4e8a-9d3c-6a2b1f0e4d7c").Inline()
	if err != nil {
		t.Fatalf("other cursor Inline: %v", err)
	}
	if err := InCatalog(other); err != nil {
		t.Errorf("InCatalog(%q) = %v; want nil", other, err)
	}
	for name, tc := range map[string]struct {
		q    Query
		want string
	}{
		"bad database":    {BackupEventsCountThrough("hq; DROP TABLE events", ts, id), "invalid identifier"},
		"empty cursor":    {BackupEventsCountThrough("hq", "", ""), "has no created_at bound"},
		"empty timestamp": {BackupEventsCountThrough("hq", "", id), "has no created_at bound"},
		"bad timestamp":   {BackupEventsCountThrough("hq", "yesterday", id), "events page bound"},
		"injected bound":  {BackupEventsCountThrough("hq", "2026-10-31' OR '1'='1", id), "events page bound"},
		"bad id":          {BackupEventsCountThrough("hq", ts, "not-a-uuid"), "events page id"},
		"id with a quote": {BackupEventsCountThrough("hq", ts, id[:35]+"'"), "events page id"},
		"empty id":        {BackupEventsCountThrough("hq", ts, ""), "events page id"},
	} {
		if _, err := tc.q.Inline(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Inline = %v; want an error containing %q", name, err, tc.want)
		}
	}
}

// TestBackupEventsCount: the unbounded count renders, refuses a bad database,
// and is admitted by InCatalog over another database.
func TestBackupEventsCount(t *testing.T) {
	t.Parallel()
	for database, want := range map[string]string{
		"gt":   "SELECT COUNT(*) AS n FROM `gt`.events",
		"rigb": "SELECT COUNT(*) AS n FROM `rigb`.events",
	} {
		got, err := BackupEventsCount(database).Inline()
		if err != nil || got != want || InCatalog(got) != nil {
			t.Errorf("BackupEventsCount(%q) = %q, %v, catalog %v; want %q", database, got, err, InCatalog(got), want)
		}
	}
	if _, err := BackupEventsCount("hq; DROP TABLE events").Inline(); err == nil || !strings.Contains(err.Error(), "invalid identifier") {
		t.Errorf("bad database Inline = %v; want invalid identifier", err)
	}
}

// TestBackupEventsPageLimitBounds: a page holds 1 to 100000 rows; both ends are
// accepted, and the refusals beyond them are in TestBackupEventsPageRefusals.
func TestBackupEventsPageLimitBounds(t *testing.T) {
	t.Parallel()
	for _, limit := range []int{1, 100000} {
		if _, err := BackupEventsPage("hq", "", "", limit).Inline(); err != nil {
			t.Errorf("limit %d refused: %v", limit, err)
		}
	}
}

// TestBackupEventsPageRefusals: each input that cannot be a literal Dolt
// compares, or a limit outside 1 to 100000, is refused with an error that
// names it, never sent as a statement. A stray id with no created_at bound is
// refused too, because there is no page it could start after.
func TestBackupEventsPageRefusals(t *testing.T) {
	t.Parallel()
	const ts = "2026-11-24 21:37:45"
	const id = "0f8fad5b-d9cb-469f-a165-70867728950e"
	for name, tc := range map[string]struct {
		q    Query
		want string
	}{
		"non-timestamp bound":       {BackupEventsPage("hq", "yesterday", id, 10), "events page bound"},
		"injected bound":            {BackupEventsPage("hq", "2026-10-31' OR '1'='1", id, 10), "events page bound"},
		"non-uuid id":               {BackupEventsPage("hq", ts, "not-a-uuid", 10), "events page id"},
		"id with a quote":           {BackupEventsPage("hq", ts, id[:35]+"'", 10), "events page id"},
		"id without a bound":        {BackupEventsPage("hq", "", id, 10), "has no created_at bound"},
		"limit zero":                {BackupEventsPage("hq", "", "", 0), "events page limit 0"},
		"limit over the cap":        {BackupEventsPage("hq", "", "", 100001), "events page limit 100001"},
		"negative limit":            {BackupEventsPage("hq", "", "", -1), "events page limit -1"},
		"bad database":              {BackupEventsPage("hq; DROP TABLE events", "", "", 10), "invalid identifier"},
		"sizes non-timestamp bound": {BackupEventsPageSizes("hq", "yesterday", id, 10), "events page bound"},
		"sizes injected bound":      {BackupEventsPageSizes("hq", "2026-10-31' OR '1'='1", id, 10), "events page bound"},
		"sizes non-uuid id":         {BackupEventsPageSizes("hq", ts, "not-a-uuid", 10), "events page id"},
		"sizes id with a quote":     {BackupEventsPageSizes("hq", ts, id[:35]+"'", 10), "events page id"},
		"sizes id without a bound":  {BackupEventsPageSizes("hq", "", id, 10), "has no created_at bound"},
		"sizes limit zero":          {BackupEventsPageSizes("hq", "", "", 0), "events page limit 0"},
		"sizes limit over the cap":  {BackupEventsPageSizes("hq", "", "", 100001), "events page limit 100001"},
		"sizes negative limit":      {BackupEventsPageSizes("hq", "", "", -1), "events page limit -1"},
		"sizes bad database":        {BackupEventsPageSizes("hq; DROP TABLE events", "", "", 10), "invalid identifier"},
		"cut non-timestamp bound":   {BackupEventsPageCut("hq", "yesterday", id, 10), "events page bound"},
		"cut injected bound":        {BackupEventsPageCut("hq", "2026-10-31' OR '1'='1", id, 10), "events page bound"},
		"cut non-uuid id":           {BackupEventsPageCut("hq", ts, "not-a-uuid", 10), "events page id"},
		"cut id with a quote":       {BackupEventsPageCut("hq", ts, id[:35]+"'", 10), "events page id"},
		"cut id without a bound":    {BackupEventsPageCut("hq", "", id, 10), "has no created_at bound"},
		"cut limit zero":            {BackupEventsPageCut("hq", "", "", 0), "events page limit 0"},
		"cut limit over the cap":    {BackupEventsPageCut("hq", "", "", 100001), "events page limit 100001"},
		"cut negative limit":        {BackupEventsPageCut("hq", "", "", -1), "events page limit -1"},
		"cut bad database":          {BackupEventsPageCut("hq; DROP TABLE events", "", "", 10), "invalid identifier"},
	} {
		_, err := tc.q.Inline()
		if err == nil {
			t.Errorf("%s: the page was sent", name)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %q does not name %q", name, err, tc.want)
		}
	}
}

// TestBackupEventsKeysetText: the After statements render created_at order with
// and without a cursor and the Group statements id order within one created_at
// with and without an id, each with its exact text; every unusable input is
// refused; and InCatalog admits each form over another cursor.
func TestBackupEventsKeysetText(t *testing.T) {
	t.Parallel()
	const ts = "2026-11-24 21:37:45"
	const id = "0f8fad5b-d9cb-469f-a165-70867728950e"
	const sizes = "id, created_at, " + eventsValueBytes
	after := "SELECT %s FROM `gt`.events ORDER BY created_at LIMIT 500"
	afterTS := "SELECT %s FROM `gt`.events WHERE created_at > '" + ts + "' ORDER BY created_at LIMIT 500"
	group := "SELECT %s FROM `gt`.events WHERE created_at = '" + ts + "' ORDER BY id LIMIT 500"
	groupID := "SELECT %s FROM `gt`.events WHERE created_at = '" + ts + "' AND id > '" + id + "' ORDER BY id LIMIT 500"
	for _, tc := range []struct {
		name, want string
		q          Query
	}{
		{"after first", fmt.Sprintf(after, cutSelectList), BackupEventsAfterCut("gt", "", 500)},
		{"after cursor", fmt.Sprintf(afterTS, cutSelectList), BackupEventsAfterCut("gt", ts, 500)},
		{"after sizes first", fmt.Sprintf(after, sizes), BackupEventsAfterSizes("gt", "", 500)},
		{"after sizes cursor", fmt.Sprintf(afterTS, sizes), BackupEventsAfterSizes("gt", ts, 500)},
		{"group first", fmt.Sprintf(group, cutSelectList), BackupEventsGroupCut("gt", ts, "", 500)},
		{"group id", fmt.Sprintf(groupID, cutSelectList), BackupEventsGroupCut("gt", ts, id, 500)},
		{"group sizes first", fmt.Sprintf(group, sizes), BackupEventsGroupSizes("gt", ts, "", 500)},
		{"group sizes id", fmt.Sprintf(groupID, sizes), BackupEventsGroupSizes("gt", ts, id, 500)},
	} {
		got, err := tc.q.Inline()
		if err != nil || got != tc.want {
			t.Errorf("%s: Inline = %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
	const otherTS = "2026-01-02 03:04:05"
	const otherID = "0c7d9e2a-5b1f-4e8a-9d3c-6a2b1f0e4d7c"
	for _, q := range []Query{
		BackupEventsAfterCut("rigb", otherTS, 5),
		BackupEventsAfterSizes("rigb", otherTS, 5),
		BackupEventsGroupCut("rigb", otherTS, otherID, 5),
		BackupEventsGroupSizes("rigb", otherTS, otherID, 5),
	} {
		stmt, err := q.Inline()
		if err != nil {
			t.Fatalf("other cursor Inline: %v", err)
		}
		if err := InCatalog(stmt); err != nil {
			t.Errorf("InCatalog(%q) = %v; want nil", stmt, err)
		}
	}
	for name, tc := range map[string]struct {
		q    Query
		want string
	}{
		"after bad database":        {BackupEventsAfterCut("hq; DROP TABLE events", "", 10), "invalid identifier"},
		"after non-timestamp":       {BackupEventsAfterCut("hq", "yesterday", 10), "events page bound"},
		"after injected bound":      {BackupEventsAfterCut("hq", "2026-10-31' OR '1'='1", 10), "events page bound"},
		"after limit zero":          {BackupEventsAfterCut("hq", "", 0), "events page limit 0"},
		"after limit over cap":      {BackupEventsAfterCut("hq", "", 100001), "events page limit 100001"},
		"after negative limit":      {BackupEventsAfterCut("hq", "", -1), "events page limit -1"},
		"after sizes bad database":  {BackupEventsAfterSizes("hq; DROP TABLE events", "", 10), "invalid identifier"},
		"after sizes non-timestamp": {BackupEventsAfterSizes("hq", "yesterday", 10), "events page bound"},
		"after sizes limit zero":    {BackupEventsAfterSizes("hq", "", 0), "events page limit 0"},
		"group bad database":        {BackupEventsGroupCut("hq; DROP TABLE events", ts, "", 10), "invalid identifier"},
		"group empty createdAt":     {BackupEventsGroupCut("hq", "", "", 10), "has no created_at bound"},
		"group empty createdAt id":  {BackupEventsGroupCut("hq", "", id, 10), "has no created_at bound"},
		"group non-timestamp":       {BackupEventsGroupCut("hq", "yesterday", "", 10), "events page bound"},
		"group injected bound":      {BackupEventsGroupCut("hq", "2026-10-31' OR '1'='1", "", 10), "events page bound"},
		"group non-uuid id":         {BackupEventsGroupCut("hq", ts, "not-a-uuid", 10), "events page id"},
		"group id with a quote":     {BackupEventsGroupCut("hq", ts, id[:35]+"'", 10), "events page id"},
		"group limit zero":          {BackupEventsGroupCut("hq", ts, "", 0), "events page limit 0"},
		"group limit over cap":      {BackupEventsGroupCut("hq", ts, "", 100001), "events page limit 100001"},
		"group negative limit":      {BackupEventsGroupCut("hq", ts, "", -1), "events page limit -1"},
		"group sizes bad db":        {BackupEventsGroupSizes("hq; DROP TABLE events", ts, "", 10), "invalid identifier"},
		"group sizes empty ts":      {BackupEventsGroupSizes("hq", "", "", 10), "has no created_at bound"},
		"group sizes non-ts":        {BackupEventsGroupSizes("hq", "yesterday", "", 10), "events page bound"},
		"group sizes bad id":        {BackupEventsGroupSizes("hq", ts, "not-a-uuid", 10), "events page id"},
		"group sizes limit zero":    {BackupEventsGroupSizes("hq", ts, "", 0), "events page limit 0"},
	} {
		if _, err := tc.q.Inline(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Inline = %v; want an error containing %q", name, err, tc.want)
		}
	}
}

// TestBackupKeepsRowNamesEachScrubClause: each row is dropped by the clause it names.
func TestBackupKeepsRowNamesEachScrubClause(t *testing.T) {
	t.Parallel()
	dropped := map[string]ScrubRow{
		"ephemeral":        {ID: "gt-1", Ephemeral: true},
		"tombstone status": {ID: "gt-1", Status: "tombstone"},
		"type message":     {ID: "gt-1", IssueType: "message"},
		"type event":       {ID: "gt-1", IssueType: "event"},
		"type agent":       {ID: "gt-1", IssueType: "agent"},
		"type convoy":      {ID: "gt-1", IssueType: "convoy"},
		"type molecule":    {ID: "gt-1", IssueType: "molecule"},
		"type role":        {ID: "gt-1", IssueType: "role"},
		"type merge-req":   {ID: "gt-1", IssueType: "merge-request"},
		"type rig":         {ID: "gt-1", IssueType: "rig"},
		"id -wisp-":        {ID: "gt-wisp-1"},
		"id -cv-":          {ID: "gt-cv-1"},
		"id -wf-":          {ID: "gt-wf-1"},
		"id test":          {ID: "test-1"},
		"id offlinebrew-":  {ID: "offlinebrew-1"},
		"id excluded":      {ID: "benchdb_1"},
		"title --":         {ID: "gt-1", Title: "--help"},
		"title Usage: ":    {ID: "gt-1", Title: "Usage: bd create"},
	}
	for name, row := range dropped {
		if BackupKeepsRow(row, []string{"benchdb_"}) {
			t.Errorf("%s: BackupKeepsRow(%+v) keeps the row, want it dropped", name, row)
		}
	}
	// A task is kept, and so is an id only resembling the prefix (the underscore is literal).
	if !BackupKeepsRow(ScrubRow{ID: "benchdb1", IssueType: "task"}, []string{"benchdb_"}) {
		t.Error("BackupKeepsRow drops a task, want it kept")
	}
}
