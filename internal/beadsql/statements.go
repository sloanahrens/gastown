package beadsql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Query is one of gastown's declared reads of bd's tables. Its text is built
// only in this package, so every bd-table statement gastown sends, through a
// DB, through `bd sql` or through `dolt sql`, is written against
// SchemaVersion here and passes ReadOnly before it leaves (gt-7iwy0.5).
// A constructor that was handed an unusable identifier carries the error,
// which surfaces where the query is run.
type Query struct {
	text string
	args []any
	err  error
}

// String is the statement with its arguments inlined, for logs and fakes.
func (q Query) String() string {
	s, err := q.Inline()
	if err != nil {
		return q.text
	}
	return s
}

// Inline returns the statement with its arguments inlined as SQL literals,
// for transports that take a statement and no arguments (`bd sql`,
// `dolt sql -q`). It refuses a statement ReadOnly refuses.
func (q Query) Inline() (string, error) {
	if q.err != nil {
		return "", q.err
	}
	s, err := inline(q.text, q.args)
	if err != nil {
		return "", err
	}
	if err := ReadOnly(s); err != nil {
		return "", err
	}
	return s, nil
}

// BdArgs returns the argv of `bd sql <flags...> <statement>`.
func (q Query) BdArgs(flags ...string) ([]string, error) {
	s, err := q.Inline()
	if err != nil {
		return nil, err
	}
	args := append([]string{"sql"}, flags...)
	return append(args, s), nil
}

// Query runs q on the database with its arguments bound by the driver.
func (d *DB) Query(ctx context.Context, q Query) (*sql.Rows, error) {
	if q.err != nil {
		return nil, q.err
	}
	return d.QueryContext(ctx, q.text, q.args...)
}

// inline replaces each ? outside quotes with the next argument as a literal.
func inline(text string, args []any) (string, error) {
	if len(args) == 0 {
		return text, nil
	}
	bare := stripQuoted(text)
	var b strings.Builder
	n := 0
	for i := 0; i < len(text); i++ {
		if bare[i] != '?' {
			b.WriteByte(text[i])
			continue
		}
		if n == len(args) {
			return "", fmt.Errorf("beadsql: %d arguments for more placeholders: %s", len(args), firstWords(text))
		}
		switch v := args[n].(type) {
		case string:
			b.WriteString(quote(v))
		case int:
			b.WriteString(strconv.Itoa(v))
		case int64:
			b.WriteString(strconv.FormatInt(v, 10))
		default:
			return "", fmt.Errorf("beadsql: cannot inline %T", v)
		}
		n++
	}
	if n != len(args) {
		return "", fmt.Errorf("beadsql: %d arguments for %d placeholders: %s", len(args), n, firstWords(text))
	}
	return b.String(), nil
}

// quote is s as a single-quoted SQL string literal.
func quote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// quoteList is values as a comma-separated list of SQL string literals.
func quoteList(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = quote(v)
	}
	return strings.Join(quoted, ", ")
}

var identifier = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// ident checks a database or table name before it is spliced in backticks.
func ident(name string) error {
	if !identifier.MatchString(name) {
		return fmt.Errorf("beadsql: invalid identifier %q", name)
	}
	return nil
}

func declared(text string) Query { return Query{text: text} }

// SchemaLevel reads the database's bd schema level (the startup handshake's
// read through `bd sql`).
func SchemaLevel() Query { return declared(SchemaLevelQuery) }

// ShowDatabases reads the databases the server serves, so a caller proves which server bd reaches.
func ShowDatabases() Query { return declared("SHOW DATABASES") }

// IssueCount counts the issues table: closed issues included, wisps (their
// own table) not. `bd count` hides infrastructure types, so it does not
// answer this.
func IssueCount() Query { return declared("SELECT COUNT(*) as cnt FROM issues") }

// TableProbe returns a row when table exists and is readable.
func TableProbe(table string) Query {
	if err := ident(table); err != nil {
		return Query{err: err}
	}
	return declared("SELECT 1 FROM `" + table + "` LIMIT 1")
}

// TableRowCount counts table in database (the daemon's served-data spot
// check over `dolt sql`).
func TableRowCount(database, table string) Query {
	for _, name := range []string{database, table} {
		if err := ident(name); err != nil {
			return Query{err: err}
		}
	}
	return declared("SELECT COUNT(*) AS cnt FROM `" + database + "`.`" + table + "`")
}

// RigHeadLimit is the most databases RigHeads reads in one statement.
const RigHeadLimit = 32

// RigHash is one database's commit hashes: Head is the commit its branch
// points at, Working the hash of its uncommitted working set.
type RigHash struct {
	Head    string
	Working string
}

// RigHeads reads @@<database>_head and @@<database>_working for every database
// named, in one statement, so one call reports whether each rig's database
// moved (gt-h4iq48). Each column is aliased to <database>_head or
// <database>_working because Dolt names an unaliased variable's column after
// the variable itself. A name is spliced into a Dolt variable, which holds
// letters, digits and underscores: a dash, legal in ident, is refused here
// rather than sent as a statement Dolt cannot parse.
// A database named twice is refused too: it would repeat its two columns, which
// ParseRigHeads can never pair, so the statement could only fail after it was
// sent.
func RigHeads(databases []string) Query {
	if len(databases) == 0 {
		return Query{err: errors.New("beadsql: RigHeads needs at least one database")}
	}
	if len(databases) > RigHeadLimit {
		return Query{err: fmt.Errorf("beadsql: RigHeads reads at most %d databases, got %d", RigHeadLimit, len(databases))}
	}
	seen := make(map[string]bool, len(databases))
	var vars []string
	for _, db := range databases {
		if err := ident(db); err != nil {
			return Query{err: err}
		}
		if strings.Contains(db, "-") {
			return Query{err: fmt.Errorf("beadsql: database %q cannot be named in a @@ variable", db)}
		}
		if seen[db] {
			return Query{err: fmt.Errorf("beadsql: database %q is named twice", db)}
		}
		seen[db] = true
		vars = append(vars, "@@"+db+"_head AS "+db+"_head", "@@"+db+"_working AS "+db+"_working")
	}
	return declared("SELECT " + strings.Join(vars, ", "))
}

// ParseRigHeads pairs a RigHeads row's columns with its values by name: each
// <database>_head with the <database>_working of the same database. A column
// that is neither, one read twice, and a database with only one of its two
// columns are errors: pairing by position would attribute one database's hash
// to another.
func ParseRigHeads(columns, row []string) (map[string]RigHash, error) {
	if len(columns) != len(row) {
		return nil, fmt.Errorf("beadsql: %d column names for %d values", len(columns), len(row))
	}
	heads, workings := map[string]string{}, map[string]string{}
	for i, name := range columns {
		if db, ok := strings.CutSuffix(name, "_head"); ok && db != "" {
			if _, dup := heads[db]; dup {
				return nil, fmt.Errorf("beadsql: column %q is read twice", name)
			}
			heads[db] = row[i]
			continue
		}
		if db, ok := strings.CutSuffix(name, "_working"); ok && db != "" {
			if _, dup := workings[db]; dup {
				return nil, fmt.Errorf("beadsql: column %q is read twice", name)
			}
			workings[db] = row[i]
			continue
		}
		return nil, fmt.Errorf("beadsql: column %q is neither <database>_head nor <database>_working", name)
	}
	out := make(map[string]RigHash, len(heads))
	for db, head := range heads {
		working, ok := workings[db]
		if !ok {
			return nil, fmt.Errorf("beadsql: column %q has no %s_working column", db+"_head", db)
		}
		out[db] = RigHash{Head: head, Working: working}
	}
	for db := range workings {
		if _, ok := heads[db]; !ok {
			return nil, fmt.Errorf("beadsql: column %q has no %s_head column", db+"_working", db)
		}
	}
	return out, nil
}

// ChildStatusesLimit is the most parents ChildStatuses reads in one statement.
const ChildStatusesLimit = 64

// ChildStatuses reads each parent that exists with its parent-child children
// and their statuses, in one statement. A parent with no children is one row
// with NULL child columns. No ids, or more than ChildStatusesLimit, is an error
// carried in the Query.
func ChildStatuses(parentIDs ...string) Query {
	if len(parentIDs) == 0 {
		return Query{err: errors.New("beadsql: ChildStatuses needs at least one parent id")}
	}
	if len(parentIDs) > ChildStatusesLimit {
		return Query{err: fmt.Errorf("beadsql: ChildStatuses reads at most %d parents, got %d", ChildStatusesLimit, len(parentIDs))}
	}
	args := make([]any, len(parentIDs))
	for i, id := range parentIDs {
		args[i] = id
	}
	return Query{
		text: "SELECT p.id, c.id, c.status FROM issues p" +
			" LEFT JOIN dependencies d ON d.depends_on_issue_id = p.id AND d.type = 'parent-child'" +
			" LEFT JOIN issues c ON c.id = d.issue_id" +
			" WHERE p.id IN (" + strings.TrimSuffix(strings.Repeat("?, ", len(parentIDs)), ", ") + ")",
		args: args,
	}
}

// ChildStatus is one child's id and status, as a ChildStatuses row reads them.
type ChildStatus struct{ ID, Status string }

// ParseChildStatuses turns ChildStatuses rows into each parent's children. A
// parent whose child columns are empty maps to an empty, non-nil list, not a
// missing entry; a row under the read's three columns is an error.
func ParseChildStatuses(rows [][]string) (map[string][]ChildStatus, error) {
	out := make(map[string][]ChildStatus, len(rows))
	for i, row := range rows {
		if len(row) < 3 {
			return nil, fmt.Errorf("beadsql: ChildStatuses row %d has %d columns, want 3", i, len(row))
		}
		parent, child, status := row[0], row[1], row[2]
		if _, ok := out[parent]; !ok {
			out[parent] = []ChildStatus{}
		}
		if child == "" && status == "" {
			continue
		}
		out[parent] = append(out[parent], ChildStatus{ID: child, Status: status})
	}
	return out, nil
}

// Doctor checks' reads. `bd list` has no ephemeral filter and folds the
// wisps tier in with --include-infra, so these stay SQL over issues alone.

// EphemeralIssues are issues-table rows flagged ephemeral: wisps stored in
// the wrong table (misclassified-wisp check).
func EphemeralIssues() Query {
	return declared(`SELECT id, title FROM issues WHERE ephemeral = 1`)
}

// UnassignedInProgress are in-progress issues with no assignee, oldest
// update first (null-assignee check).
func UnassignedInProgress() Query {
	return declared(`SELECT id, title, updated_at FROM issues WHERE status = 'in_progress' AND (assignee IS NULL OR assignee = '') ORDER BY updated_at ASC`)
}

// InProgressByAge are in-progress issues, oldest update first (stuck-patrol
// check).
func InProgressByAge() Query {
	return declared(`SELECT id, title, status, updated_at FROM issues WHERE status = 'in_progress' ORDER BY updated_at ASC`)
}

// LabelPresent returns a row when id carries label in this database.
func LabelPresent(id, label string) Query {
	return declared("SELECT 1 AS present FROM labels WHERE issue_id = " + quote(id) + " AND label = " + quote(label) + " LIMIT 1")
}

// CommentsOf reads the comments of the issues named ids in one query: one row
// per comment, with the issue id, its author, its text and when it was written,
// so a caller reading many beads pays one read instead of one per bead
// (gt-ueaagp).
//
// Every id the issues table holds answers with at least one row, so a bead
// with no comments is an answer (commented 0, its comment columns empty) and
// not a bead the read must go back for. An id the issues table does not hold
// contributes no row at all, and only such an id needs a read of its own.
//
// created_at keeps the sub-second digits the column holds, in the RFC3339 UTC
// form bd's own `comments --json` reports, so the times a caller compares from
// the two reads parse to the same instant.
func CommentsOf(ids []string) Query {
	if len(ids) == 0 {
		return Query{err: errors.New("beadsql: CommentsOf needs at least one issue id")}
	}
	return declared("SELECT i.id AS issue_id, CASE WHEN c.id IS NULL THEN 0 ELSE 1 END AS commented" +
		", COALESCE(c.author, '') AS author, COALESCE(c.text, '') AS text" +
		", COALESCE(DATE_FORMAT(c.created_at, '%Y-%m-%dT%H:%i:%s.%fZ'), '') AS created_at" +
		" FROM issues i LEFT JOIN comments c ON c.issue_id = i.id" +
		" WHERE i.id IN (" + quoteList(ids) + ")" +
		" ORDER BY i.id, c.created_at")
}

// wispRowSelect is the SELECT list the row-only wisps reads share, derived
// from the preload column list so the two stay in step; internal/beads'
// bdSQLIssueRow decodes it. The LEFT JOIN on wisp_labels populates
// labels_csv; a read that filters on a label adds its own INNER JOIN, before
// wispRowGroupBy.
func wispRowSelect() string {
	return preloadRowSelect("w", "''", "", false) + preloadRowTableJoin("w", "wisps", "wisp_labels")
}

func wispRowGroupBy() string { return preloadRowGroupBy("w") }

// AllWisps reads every wisp with its labels.
func AllWisps() Query { return declared(wispRowSelect() + wispRowGroupBy()) }

// WispsWithLabels reads every wisp carrying any of labels, with all its
// labels. The INNER JOIN hides a wisp without a label row.
func WispsWithLabels(labels []string) Query {
	return declared(wispRowSelect() +
		" JOIN wisp_labels l ON w.id = l.issue_id" +
		" WHERE l.label IN (" + quoteList(labels) + ")" +
		wispRowGroupBy())
}

// The preload read — PreloadedBeads behind *Beads.PreloadBeads — returns the
// rig's wisps, the issues its caller asked for, and the dependency rows of
// both, in one round trip: ListMergeRequests hydrates its merge requests out of
// those rows rather than paying a `bd show --json <ids>` per rig (gt-7dctf),
// and the two tables share the statement because one caller wants both and each
// read is a subprocess (gt-59p7e).
//
// The read is one UNION ALL of four arms: the wisps, their dependency rows,
// the issues, their dependency rows. A row arm is a table's own rows, tagged
// dep_row = 0 and src with the table the row came from; a dependency arm is one
// row per dependency of those rows, tagged dep_row = 1 and keyed to the row it
// belongs to by dep_issue_id. Every arm renders its columns from
// preloadColumns, so the four line up column for column by construction rather
// than by hand-kept lists staying in step.

// depTargetExpr is bd's own resolution of a dependency row's target: the
// first non-null of the three typed target columns (issueops.DepTargetExpr).
const depTargetExpr = "COALESCE(d.depends_on_issue_id, d.depends_on_wisp_id, d.depends_on_external)"

// preloadColumn is one column shared by the reads in this file: the row
// expression ({t} is the row table's alias, {issue_type} the one column the
// tables source differently, {src} the name of the table the arm reads) and
// what a dependency row puts in the same position. A row-only read — one with
// neither a dependency half to line up with nor a second table to tell its rows
// apart — drops the columns only the preload carries (preloadOnly).
type preloadColumn struct {
	row         string
	dep         string
	preloadOnly bool
}

// preloadColumns is that shared list: every column the issues and wisps reads
// select, plus close_reason (`bd list` reports it; the wisps reads did not
// select it), the src tag naming the row's table, and the dep_* columns. One
// list serves every read, so a column added here reaches all of them; a read
// with no use for one still decodes it and ignores it.
var preloadColumns = []preloadColumn{
	{row: "{t}.id", dep: "d.issue_id"},
	{row: "{src} AS src", dep: "{src} AS src", preloadOnly: true},
	{row: "{t}.title", dep: "''"},
	{row: "{t}.description", dep: "''"},
	{row: "{t}.status", dep: "''"},
	{row: "{t}.priority", dep: "0"},
	// The one column the two tables source differently, and so the one place a
	// row arm writes a constant where the other has a column. It is aliased
	// because a UNION takes its output column names from its first arm — the
	// wisps one, which has no issue_type to name — and an unaliased '' there
	// would rename the issues' own issue_type out from under internal/beads'
	// bdSQLIssueRow, which decodes by name.
	{row: "{issue_type} AS issue_type", dep: "'' AS issue_type"},
	{row: "{t}.assignee", dep: "''"},
	// The two datetime columns are NULL, not '', on a dependency row: a UNION
	// takes its column types from its first half, and the reads' ORDER BY then
	// sorts these as datetimes, which Dolt refuses to read '' as.
	{row: "{t}.created_at", dep: "NULL"},
	{row: "{t}.updated_at", dep: "NULL"},
	{row: "{t}.created_by", dep: "''"},
	{row: "{t}.ephemeral", dep: "0"},
	{row: "{t}.close_reason", dep: "''"},
	{row: "GROUP_CONCAT(al.label) as labels_csv", dep: "''"},
	{row: "0 AS dep_row", dep: "1 AS dep_row", preloadOnly: true},
	{row: "'' AS dep_issue_id", dep: "d.issue_id", preloadOnly: true},
	{row: "'' AS dep_type", dep: "d.type", preloadOnly: true},
	{row: "'' AS dep_id", dep: "COALESCE(tw.id, ti.id)", preloadOnly: true},
	{row: "'' AS dep_status", dep: "COALESCE(tw.status, ti.status)", preloadOnly: true},
	{row: "'' AS dep_close_reason", dep: "COALESCE(tw.close_reason, ti.close_reason)", preloadOnly: true},
	{row: "'' AS dep_title", dep: "COALESCE(tw.title, ti.title)", preloadOnly: true},
	{row: "0 AS dep_priority", dep: "COALESCE(tw.priority, ti.priority)", preloadOnly: true},
	{row: "'' AS dep_issue_type", dep: "COALESCE(tw.issue_type, ti.issue_type)", preloadOnly: true},
}

// preloadRowSelect renders a row arm for alias, with the columns only the
// preload carries included when the arm has a dependency half for them to line
// up with. issueType stands in for {issue_type}: a wisp's Type stays "" because
// the wisps table's own issue_type column ('task', 'molecule', and so on) is not
// the bead's type, so the wisps reads pass a constant there. src names the
// table this arm reads, which is what tells one table's rows from another's now
// that a single statement answers for both.
func preloadRowSelect(alias, issueType, src string, withDeps bool) string {
	var exprs []string
	for _, c := range preloadColumns {
		if c.preloadOnly && !withDeps {
			continue
		}
		exprs = append(exprs, preloadSubstitute(c.row, alias, issueType, quote(src)))
	}
	return "SELECT " + strings.Join(exprs, ", ")
}

// preloadRowGroupBy collapses the one-row-per-label join into one row per row
// of the row table, with labels_csv carrying the labels. Grouping by that
// table's id is enough: every other column selected from it is functionally
// dependent on its primary key, and labels_csv is the only aggregate. A
// constant cannot be listed here at all — Dolt reads one as a column ordinal —
// which is what the wisps read's {issue_type} renders to.
func preloadRowGroupBy(alias string) string { return " GROUP BY " + alias + ".id" }

// preloadRowTableJoin is the row half's FROM clause for a read over table,
// whose labels live in labelsTable.
func preloadRowTableJoin(alias, table, labelsTable string) string {
	return " FROM " + table + " " + alias + " LEFT JOIN " + labelsTable + " al ON " + alias + ".id = al.issue_id"
}

// preloadDependencyRows is the dependency half: one row per dependency of a
// row in scope, carrying the relation type and the target's own status, close
// reason, title, priority and type, under the dep_* names. scope is the
// subquery naming the depending ids, which are the rows the read returned.
//
// The target is resolved the way bd resolves it — depTargetExpr, then looked
// up in the issues and wisps tables — so a dependency whose target this
// database does not hold (an external id from another rig) drops out here
// exactly as bd drops it from `bd show`, and a target that is itself a wisp
// resolves. Dependencies of wisps carry their targets in wisps, so both
// tables have to be joined for either read.
func preloadDependencyRows(depTable, scope, src string) string {
	exprs := make([]string, len(preloadColumns))
	for i, c := range preloadColumns {
		exprs[i] = strings.ReplaceAll(c.dep, "{src}", quote(src))
	}
	return "SELECT " + strings.Join(exprs, ", ") +
		" FROM " + depTable + " d" +
		" LEFT JOIN issues ti ON ti.id = " + depTargetExpr +
		" LEFT JOIN wisps tw ON tw.id = " + depTargetExpr +
		" WHERE (ti.id IS NOT NULL OR tw.id IS NOT NULL)" +
		" AND d.issue_id IN (" + scope + ")"
}

func preloadSubstitute(expr, alias, issueType, src string) string {
	expr = strings.ReplaceAll(expr, "{t}", alias)
	expr = strings.ReplaceAll(expr, "{issue_type}", issueType)
	return strings.ReplaceAll(expr, "{src}", src)
}

// PreloadedBeads is the single read behind *Beads.PreloadBeads: every wisp in
// the rig with its labels — unfiltered by label, because the agent side of the
// preload runs type and ID fallbacks over wisps the label join cannot see
// (gt-92zx) — every issue carrying any of labels or in any of statuses with
// its labels, and the dependency rows of both, in one bd sql round trip
// (gt-59p7e).
//
// The issue rows come back as `bd list` orders them — priority, then age —
// because the snapshot preserves that order and its readers rely on it;
// dep_row first keeps the dependency rows after the rows they belong to. The
// ORDER BY closes the whole statement because a UNION takes only one and it has
// to be last. Labels and statuses are what scope the issue arms: with both
// empty the read is the wisps alone, which is still a read worth making, so
// that is not a caller error.
func PreloadedBeads(labels, statuses []string) Query {
	arms := []string{
		preloadRowSelect("w", "''", WispSrc, true) +
			preloadRowTableJoin("w", "wisps", "wisp_labels") +
			wispRowGroupBy(),
		preloadDependencyRows("wisp_dependencies", "SELECT id FROM wisps", WispSrc),
	}
	if clauses := issueScopeClauses("i", labels, statuses); len(clauses) > 0 {
		scope := strings.Join(issueScopeClauses("i2", labels, statuses), " OR ")
		arms = append(arms,
			preloadRowSelect("i", "i.issue_type", IssueSrc, true)+
				preloadRowTableJoin("i", "issues", "labels")+
				" WHERE "+strings.Join(clauses, " OR ")+
				preloadRowGroupBy("i"),
			preloadDependencyRows("dependencies", "SELECT i2.id FROM issues i2 WHERE "+scope, IssueSrc),
		)
	}
	return declared(strings.Join(arms, " UNION ALL ") + " ORDER BY " + preloadOrderBy)
}

// The values PreloadedBeads tags its rows with, so a reader can tell which
// table an arm's row came from (internal/beads' splitPreloadRows). They are the
// values the union emits, under the src output column, not the SQL literals
// around them.
const (
	WispSrc  = "wisp"
	IssueSrc = "issue"
)

// preloadOrderBy is PreloadedBeads' ORDER BY, at the end of the whole UNION
// because a UNION takes only one and it has to come last. dep_row first keeps
// the dependency rows after the rows they belong to, so the issue rows keep
// the order `bd list` gives them — priority, then age — which the snapshot
// preserves and the readers rely on. These are the output column names of the
// union's first arm, which is what an ORDER BY over a UNION sees.
const preloadOrderBy = "dep_row, priority, created_at, id"

// issueScopeClauses are the WHERE terms PreloadedBeads selects its issue rows
// on, written against alias so that the dependency arm's scope subquery asks
// the same question of the same rows.
func issueScopeClauses(alias string, labels, statuses []string) []string {
	var clauses []string
	if len(labels) > 0 {
		clauses = append(clauses, alias+".id IN (SELECT issue_id FROM labels WHERE label IN ("+quoteList(labels)+"))")
	}
	if len(statuses) > 0 {
		clauses = append(clauses, alias+".status IN ("+quoteList(statuses)+")")
	}
	return clauses
}

// JournalHead reads the events journal's sequence counter: the highest seq
// ever assigned, which stays the journal's head even after a prune deleted
// every row. It is what tells a stuck cursor from a caught-up one, and a
// viewer polls it first so a store whose journal has not moved pays for one
// indexed row and no scan (gt-jw9sr).
func JournalHead() Query { return declared("SELECT next_seq FROM bd_events_seq WHERE id = 0") }

// JournalTail reads journal rows with seq above since, in seq order, at most
// limit of them (0 = all). The columns are the ones a viewer publishes, in
// bd's own read of the table: CAST(ts AS CHAR) normalizes the DATETIME to a
// string, and issue_json is the issue's state after the mutation — null on a
// delete.
//
// Read limit+1 rows to learn whether more follow: a page that comes back full
// is not a page that ended.
func JournalTail(since int64, limit int) Query {
	text := "SELECT seq, CAST(ts AS CHAR), op, issue_id, actor, issue_json" +
		" FROM bd_events_journal WHERE seq > ? ORDER BY seq ASC"
	if limit > 0 {
		text += " LIMIT " + strconv.Itoa(limit)
	}
	return Query{text: text, args: []any{since}}
}

// ExternalMoleculesAttachedTo reads the open molecule wisps that block, or are
// parented under, beadID through an external:<rig>:<id> target. Only a
// bd-backed store runs it: nothing shows bd's dep list --direction=up returns
// an external-target dependent, so sling keeps this read instead of trusting
// the seam there (gt-ceunz). The tracker answers external targets through
// DepListUp (gt-etvxc), so a tracker store never runs this statement.
func ExternalMoleculesAttachedTo(beadID string) Query {
	id := quote(beadID)
	return declared(`SELECT DISTINCT wisp_dependencies.issue_id FROM wisp_dependencies JOIN wisps ON wisps.id = wisp_dependencies.issue_id WHERE wisps.issue_type = 'molecule' AND wisps.status NOT IN ('closed', 'tombstone') AND wisp_dependencies.type IN ('blocks', 'conditional-blocks', 'parent-child') AND (wisp_dependencies.depends_on_external = ` + id + ` OR depends_on_external LIKE ` + quote(externalSuffixPattern(beadID)) + ` ESCAPE '!')`)
}

// externalSuffixPattern matches an external:<prefix>:<id> target naming id,
// escaping _ with ! (not valid in a bead ID) so it stays literal.
func externalSuffixPattern(id string) string {
	return "%:" + strings.ReplaceAll(id, "_", "!_")
}

// RawDeps reads dependency rows of issueID straight from the dependencies
// table, without bd's join to issues, so targets in other databases still
// show. direction "up" reads the dependents (column issue_id); anything else
// reads the targets (column depends_on_id). depType "" means every type.
func RawDeps(issueID, direction, depType string) Query {
	var q Query
	if direction == "up" {
		q = Query{
			text: "SELECT issue_id FROM dependencies WHERE (depends_on_issue_id = ? OR depends_on_wisp_id = ? OR depends_on_external LIKE ? ESCAPE '!')",
			args: []any{issueID, issueID, externalSuffixPattern(issueID)},
		}
	} else {
		q = Query{
			text: "SELECT COALESCE(depends_on_issue_id, depends_on_wisp_id, depends_on_external) AS depends_on_id FROM dependencies WHERE issue_id = ?",
			args: []any{issueID},
		}
	}
	if depType != "" {
		q.text += " AND type = ?"
		q.args = append(q.args, depType)
	}
	return q
}

// backupScrub keeps the durable work product (bugs, features, tasks, epics,
// chores) of an issues export and drops ephemeral and infrastructure rows.
const backupScrub = ` WHERE (ephemeral IS NULL OR ephemeral != 1)` +
	` AND status != 'tombstone'` +
	` AND issue_type NOT IN ('message', 'event', 'agent', 'convoy', 'molecule', 'role', 'merge-request', 'rig')` +
	` AND id NOT LIKE '%-wisp-%'` +
	` AND id NOT LIKE '%-cv-%'` +
	` AND id NOT LIKE '%-wf-%'` +
	` AND id NOT LIKE 'test%'`

// backupScrubTail follows the per-prefix exclusions.
const backupScrubTail = ` AND id NOT LIKE 'offlinebrew-%'` +
	` AND title NOT LIKE '--%'` +
	` AND title NOT LIKE 'Usage: %'`

// ScrubRow is the part of an issues row the backup scrub reads.
type ScrubRow struct {
	ID, Title, IssueType, Status string
	Ephemeral                    bool
}

// BackupKeepsRow is the Go twin of backupScrub and backupScrubTail, clause for
// clause, with the excludeIDPrefixes arm between them.
func BackupKeepsRow(row ScrubRow, excludeIDPrefixes []string) bool {
	excluded := slices.ContainsFunc(excludeIDPrefixes, func(p string) bool { return strings.HasPrefix(row.ID, p) })
	return !row.Ephemeral && row.Status != "tombstone" &&
		!slices.Contains([]string{"message", "event", "agent", "convoy", "molecule", "role", "merge-request", "rig"}, row.IssueType) &&
		!strings.Contains(row.ID, "-wisp-") && !strings.Contains(row.ID, "-cv-") && !strings.Contains(row.ID, "-wf-") &&
		!strings.HasPrefix(row.ID, "test") && !excluded &&
		!strings.HasPrefix(row.ID, "offlinebrew-") && !strings.HasPrefix(row.Title, "--") && !strings.HasPrefix(row.Title, "Usage: ")
}

// BackupIssues reads every column of database's issues for the JSONL
// backup, ordered by id. With scrub it keeps only durable work product,
// and drops ids starting with any of excludeIDPrefixes (the test-database
// prefixes, matched literally).
func BackupIssues(database string, scrub bool, excludeIDPrefixes []string) Query {
	if err := ident(database); err != nil {
		return Query{err: err}
	}
	text := "SELECT * FROM `" + database + "`.issues"
	if scrub {
		text += backupScrub
		for _, p := range excludeIDPrefixes {
			text += ` AND id NOT LIKE ` + quote(strings.ReplaceAll(p, "_", `\_`)+"%")
		}
		text += backupScrubTail
	}
	return declared(text + " ORDER BY id")
}

// BackupTable reads every column of database's table for the JSONL backup,
// ordered by its first column.
func BackupTable(database, table string) Query {
	for _, name := range []string{database, table} {
		if err := ident(name); err != nil {
			return Query{err: err}
		}
	}
	return declared(fmt.Sprintf("SELECT * FROM `%s`.`%s` ORDER BY 1", database, table))
}

// BackupRowCounts counts database's issues and events tables in one row, the
// counts a backup manifest records per database (Manifest.Counts).
func BackupRowCounts(database string) Query {
	if err := ident(database); err != nil {
		return Query{err: err}
	}
	return declared("SELECT (SELECT COUNT(*) FROM `" + database + "`.issues), (SELECT COUNT(*) FROM `" + database + "`.events)")
}

// BackupEventsColumns lists the column names of database's events table, so the
// backup can refuse a column its cut statements do not name.
func BackupEventsColumns(database string) Query {
	if err := ident(database); err != nil {
		return Query{err: err}
	}
	return declared("SELECT column_name AS name FROM information_schema.columns WHERE table_schema = " + quote(database) + " AND table_name = 'events' ORDER BY ordinal_position")
}

// eventsTimestamp matches the forms Dolt emits for a datetime column (the two
// internal/tracker/migrate/rows.go parses), so a boundary read back from an
// exported row can be compared against the column as a literal.
var eventsTimestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}(\.\d{1,9})?(Z|[+-]\d{2}:\d{2})?$`)

// TimestampLiteral reports whether s is a created_at value BackupEvents accepts
// as its bound.
func TimestampLiteral(s string) bool { return eventsTimestamp.MatchString(s) }

// BackupEvents reads every column of database's events table for the JSONL
// backup, ordered by created_at, id: the indexed column, then the id, is the
// order an appended export file holds (gt-l7eeb). A since that is not a
// timestamp is refused rather than spliced in, because a literal Dolt cannot
// compare would match no row and read as "nothing new".
func BackupEvents(database, since string) Query {
	return eventsBackup(database, "*", since)
}

// eventsCutSelect is the backup's cut select list: 8193 characters always
// holds the first 8192 bytes and the start of the next rune, and each _bytes
// column carries the stored LENGTH when the value was longer, NULL when it was
// whole so Dolt leaves the field out of the row's JSON.
const eventsCutSelect = "id, issue_id, event_type, actor, created_at, comment" +
	", LEFT(old_value, 8193) AS old_value, IF(LENGTH(old_value) > 8192, LENGTH(old_value), NULL) AS old_value_bytes" +
	", LEFT(new_value, 8193) AS new_value, IF(LENGTH(new_value) > 8192, LENGTH(new_value), NULL) AS new_value_bytes"

// BackupEventsCut reads database's events table as BackupEvents does, with
// old_value and new_value cut at 8192 bytes and their stored lengths in
// old_value_bytes and new_value_bytes when cut.
func BackupEventsCut(database, since string) Query {
	return eventsBackup(database, eventsCutSelect, since)
}

// eventsBackup builds BackupEvents's statement with columns as its select list.
func eventsBackup(database, columns, since string) Query {
	if err := ident(database); err != nil {
		return Query{err: err}
	}
	text := "SELECT " + columns + " FROM `" + database + "`.events"
	if since != "" {
		if !TimestampLiteral(since) {
			return Query{err: fmt.Errorf("beadsql: invalid events bound %q", since)}
		}
		text += " WHERE created_at >= " + quote(since)
	}
	return declared(text + " ORDER BY created_at, id")
}

// BackupEventIDs reads only id and created_at of database's events rows at or
// after since, the columns eventsWatermarkColumns needs, never the old and new
// values. It applies BackupEvents's checks and leaves the order unspecified.
func BackupEventIDs(database, since string) Query {
	if err := ident(database); err != nil {
		return Query{err: err}
	}
	text := "SELECT id, created_at FROM `" + database + "`.events"
	if since != "" {
		if !TimestampLiteral(since) {
			return Query{err: fmt.Errorf("beadsql: invalid events bound %q", since)}
		}
		text += " WHERE created_at >= " + quote(since)
	}
	return declared(text)
}

// maxEventsPage caps one page, so a read is never the whole table at once.
const maxEventsPage = 100000

// eventsID matches the 36-character UUID form of an events id. A page's last
// id is compared as a literal of that shape only.
var eventsID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// BackupEventsPage reads one page of database's events table in the order
// BackupEvents appends in, at most limit rows (1 to 100000). With
// afterCreatedAt set, the page starts after that row: the rows created later,
// or created at the same instant with a later id. A bound that is not a
// timestamp, or an id that is not a UUID, is refused for the reason
// BackupEvents refuses its bound.
func BackupEventsPage(database, afterCreatedAt, afterID string, limit int) Query {
	return eventsPage(database, "*", afterCreatedAt, afterID, limit)
}

// BackupEventsPageCut reads one page of database's events table as
// BackupEventsPage does, with old_value and new_value cut at 8192 bytes and
// their stored lengths in old_value_bytes and new_value_bytes when cut.
func BackupEventsPageCut(database, afterCreatedAt, afterID string, limit int) Query {
	return eventsPage(database, eventsCutSelect, afterCreatedAt, afterID, limit)
}

// eventsValueBytes is the stored length of the three text columns a page's
// values come from, summed per row.
const eventsValueBytes = "COALESCE(LENGTH(old_value),0) + COALESCE(LENGTH(new_value),0) + COALESCE(LENGTH(comment),0) AS value_bytes"

// BackupEventsPageSizes reads the page BackupEventsPage reads, with the same
// bounds, refusals and order, but only id, created_at and value_bytes per row,
// so a caller can bound a page by bytes without the values leaving the server.
func BackupEventsPageSizes(database, afterCreatedAt, afterID string, limit int) Query {
	return eventsPage(database, "id, created_at, "+eventsValueBytes, afterCreatedAt, afterID, limit)
}

// BackupEventsAfterCut reads database's events rows created after createdAt in
// created_at order, at most limit rows, with BackupEventsPageCut's select list;
// an empty createdAt has no WHERE, and ORDER BY created_at alone is covered by
// idx_events_created_at, so the engine stops at limit without a sort.
func BackupEventsAfterCut(database, createdAt string, limit int) Query {
	return eventsAfter(database, eventsCutSelect, createdAt, limit)
}

// BackupEventsAfterSizes reads BackupEventsAfterCut's rows with
// BackupEventsPageSizes's select list.
func BackupEventsAfterSizes(database, createdAt string, limit int) Query {
	return eventsAfter(database, "id, created_at, "+eventsValueBytes, createdAt, limit)
}

// BackupEventsGroupCut reads database's events rows created at createdAt with
// an id after afterID in id order, at most limit rows, with
// BackupEventsPageCut's select list; an empty afterID has no id term and an
// empty createdAt is refused.
func BackupEventsGroupCut(database, createdAt, afterID string, limit int) Query {
	return eventsGroup(database, eventsCutSelect, createdAt, afterID, limit)
}

// BackupEventsGroupSizes reads BackupEventsGroupCut's rows with
// BackupEventsPageSizes's select list.
func BackupEventsGroupSizes(database, createdAt, afterID string, limit int) Query {
	return eventsGroup(database, "id, created_at, "+eventsValueBytes, createdAt, afterID, limit)
}

// eventsPageHead checks the inputs every events page constructor refuses and
// returns the SELECT prefix.
func eventsPageHead(database, columns string, limit int) (string, error) {
	if err := ident(database); err != nil {
		return "", err
	}
	if limit < 1 || limit > maxEventsPage {
		return "", fmt.Errorf("beadsql: events page limit %d is outside 1 to %d", limit, maxEventsPage)
	}
	return "SELECT " + columns + " FROM `" + database + "`.events", nil
}

// eventsAfter builds a created_at index page with columns as its select list.
func eventsAfter(database, columns, createdAt string, limit int) Query {
	text, err := eventsPageHead(database, columns, limit)
	if err != nil {
		return Query{err: err}
	}
	if createdAt != "" {
		if !TimestampLiteral(createdAt) {
			return Query{err: fmt.Errorf("beadsql: invalid events page bound %q", createdAt)}
		}
		text += " WHERE created_at > " + quote(createdAt)
	}
	return declared(text + " ORDER BY created_at LIMIT " + strconv.Itoa(limit))
}

// eventsGroup builds an id page within one created_at value with columns as its
// select list.
func eventsGroup(database, columns, createdAt, afterID string, limit int) Query {
	text, err := eventsPageHead(database, columns, limit)
	if err != nil {
		return Query{err: err}
	}
	if createdAt == "" {
		return Query{err: fmt.Errorf("beadsql: events page id %q has no created_at bound", afterID)}
	}
	if !TimestampLiteral(createdAt) {
		return Query{err: fmt.Errorf("beadsql: invalid events page bound %q", createdAt)}
	}
	text += " WHERE created_at = " + quote(createdAt)
	if afterID != "" {
		if !eventsID.MatchString(afterID) {
			return Query{err: fmt.Errorf("beadsql: invalid events page id %q", afterID)}
		}
		text += " AND id > " + quote(afterID)
	}
	return declared(text + " ORDER BY id LIMIT " + strconv.Itoa(limit))
}

// eventsPage builds one keyset page of database's events table with columns as
// its select list. Every checked input is checked here, so each page constructor
// refuses the same inputs.
//
// The created_at >= bound is redundant in logic with the keyset, but a bare OR
// cannot seek an index; the bound lets the engine scan idx_events_created_at.
func eventsPage(database, columns, afterCreatedAt, afterID string, limit int) Query {
	if err := ident(database); err != nil {
		return Query{err: err}
	}
	if limit < 1 || limit > maxEventsPage {
		return Query{err: fmt.Errorf("beadsql: events page limit %d is outside 1 to %d", limit, maxEventsPage)}
	}
	text := "SELECT " + columns + " FROM `" + database + "`.events"
	switch {
	case afterCreatedAt != "":
		if !TimestampLiteral(afterCreatedAt) {
			return Query{err: fmt.Errorf("beadsql: invalid events page bound %q", afterCreatedAt)}
		}
		if !eventsID.MatchString(afterID) {
			return Query{err: fmt.Errorf("beadsql: invalid events page id %q", afterID)}
		}
		ts := quote(afterCreatedAt)
		text += " WHERE created_at >= " + ts + " AND (created_at > " + ts + " OR (created_at = " + ts + " AND id > " + quote(afterID) + "))"
	case afterID != "":
		return Query{err: fmt.Errorf("beadsql: events page id %q has no created_at bound", afterID)}
	}
	return declared(text + " ORDER BY created_at, id LIMIT " + strconv.Itoa(limit))
}

// BackupEventsLast returns the id and created_at of the newest events row, so
// a full export can tell the end of the table from a page that came back short.
func BackupEventsLast(database string) Query {
	if err := ident(database); err != nil {
		return Query{err: err}
	}
	return declared("SELECT id, created_at FROM `" + database + "`.events ORDER BY created_at DESC, id DESC LIMIT 1")
}

// BackupEventsCountThrough counts database's events rows through the keyset
// cursor (createdAt, id): rows created earlier, or at that instant with an id
// at or before id. Database, timestamp and id are refused as eventsPage refuses
// them, and an empty cursor is refused because it has no bound to count to.
func BackupEventsCountThrough(database, createdAt, id string) Query {
	if err := ident(database); err != nil {
		return Query{err: err}
	}
	if createdAt == "" {
		return Query{err: fmt.Errorf("beadsql: events page id %q has no created_at bound", id)}
	}
	if !TimestampLiteral(createdAt) {
		return Query{err: fmt.Errorf("beadsql: invalid events page bound %q", createdAt)}
	}
	if !eventsID.MatchString(id) {
		return Query{err: fmt.Errorf("beadsql: invalid events page id %q", id)}
	}
	ts := quote(createdAt)
	return declared("SELECT COUNT(*) AS n FROM `" + database + "`.events WHERE created_at < " + ts + " OR (created_at = " + ts + " AND id <= " + quote(id) + ")")
}

// BackupEventsCount counts every row in database's events table, so a full
// export that wrote no rows can still be compared with the table.
func BackupEventsCount(database string) Query {
	if err := ident(database); err != nil {
		return Query{err: err}
	}
	return declared("SELECT COUNT(*) AS n FROM `" + database + "`.events")
}
