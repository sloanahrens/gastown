package beadsql

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// TestShapeReducesValuesToPlaceholders: each literal, number, backtick identifier and IN list of any length becomes its placeholder.
func TestShapeReducesValuesToPlaceholders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt, want string }{
		{"literal and number", "SELECT id FROM issues WHERE id = 'gt-1' AND priority = 2",
			"select id from issues where id = ? and priority = ?"},
		{"in list of one", "SELECT id FROM issues WHERE id IN ('gt-1')",
			"select id from issues where id in ( ?... )"},
		{"in list of five", "SELECT id FROM issues WHERE id IN ('a', 'b', 'c', 'd', 'e')",
			"select id from issues where id in ( ?... )"},
		{"backtick identifiers", "SELECT * FROM `hq`.`issues`", "select * from ?db . `issues`"},
		{"numbers with fraction and exponent", "SELECT 1, 1.5, 2e3, x = 4",
			"select ? , ? , ? , x = ?"},
		{"digits inside an identifier stay", "SELECT col2 FROM t1 WHERE a = 'x'",
			"select col2 from t1 where a = ?"},
		{"doubled and backslash escapes", `SELECT 'it''s', "a\"b", 'c\'d'`, "select ? , ? , ?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Shape(tc.stmt)
			if err != nil || got != tc.want {
				t.Errorf("Shape(%q) = %q, %v; want %q", tc.stmt, got, err, tc.want)
			}
		})
	}
}

// TestShapeReducesHexAndBitLiterals: a hexadecimal or bit literal, in either spelling, is one placeholder.
func TestShapeReducesHexAndBitLiterals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt string }{
		{"hex 0x", "SELECT 0x1F"},
		{"hex X quoted", "SELECT X'1F'"},
		{"hex x quoted, lowercase", "SELECT x'1f'"},
		{"bit 0b", "SELECT 0b101"},
		{"bit b quoted", "SELECT b'101'"},
		{"bit B quoted", "SELECT B'101'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Shape(tc.stmt)
			if err != nil || got != "select ?" {
				t.Errorf("Shape(%q) = %q, %v; want %q", tc.stmt, got, err, "select ?")
			}
		})
	}
}

// TestShapeOneShapeForOneStatementText: statements that differ only in their values, in the length of an IN list, or in the spelling of a hex or bit literal share one shape.
func TestShapeOneShapeForOneStatementText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, a, b string }{
		{"literal values", "SELECT * FROM issues WHERE id = 'gt-1'", "SELECT * FROM issues WHERE id = 'gt-2'"},
		{"in list lengths", "SELECT id FROM t WHERE id IN (1)", "SELECT id FROM t WHERE id IN (1, 2, 3, 4, 5)"},
		{"backtick database names", "SELECT * FROM `hq`.`issues`", "SELECT * FROM `rig`.`issues`"},
		{"hex values", "SELECT 0x1F", "SELECT 0xAB"},
		{"bit values", "SELECT b'101'", "SELECT 0b011"},
		{"minus values", "SELECT -1", "SELECT -2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a, errA := Shape(tc.a)
			b, errB := Shape(tc.b)
			if errA != nil || errB != nil || a != b {
				t.Errorf("Shape(%q) = %q, %v; Shape(%q) = %q, %v; want one shape", tc.a, a, errA, tc.b, b, errB)
			}
		})
	}
}

// TestShapeIgnoresWhitespaceAndCase: runs of whitespace of any kind, leading and trailing whitespace, and letter case leave the shape unchanged.
func TestShapeIgnoresWhitespaceAndCase(t *testing.T) {
	t.Parallel()
	const want = "select id from issues where id in ( ?... ) and priority = ?"
	for _, tc := range []struct{ name, stmt string }{
		{"single spaces, upper case", "SELECT id FROM issues WHERE id IN ('a', 'b') AND priority = 2"},
		{"mixed whitespace runs", "select   id\tfrom\n issues\r\nwhere  id in ('a',\t'b') and priority = 2"},
		{"leading and trailing whitespace, mixed case", "  Select Id From ISSUES Where Id In ('x', 'y') And Priority = 9  "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Shape(tc.stmt)
			if err != nil || got != want {
				t.Errorf("Shape(%q) = %q, %v; want %q", tc.stmt, got, err, want)
			}
		})
	}
}

// TestShapeIgnoresSpacingPresence: statements that differ only in whether a space separates two tokens share one shape.
func TestShapeIgnoresSpacingPresence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt, want string }{
		{"operator with no spaces", "SELECT x FROM t WHERE a=1", "select x from t where a = ?"},
		{"operator with spaces", "SELECT x FROM t WHERE a = 1", "select x from t where a = ?"},
		{"operator with two spaces and a newline", "SELECT x FROM t WHERE a  =\n1", "select x from t where a = ?"},
		{"dot with no spaces", "SELECT a.b FROM t", "select a . b from t"},
		{"dot with spaces", "SELECT a . b FROM t", "select a . b from t"},
		{"minus with a space before the digits", "SELECT x FROM t WHERE a = - 2", "select x from t where a = - ?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Shape(tc.stmt)
			if err != nil || got != tc.want {
				t.Errorf("Shape(%q) = %q, %v; want %q", tc.stmt, got, err, tc.want)
			}
		})
	}
}

// TestShapeNeverFoldsMinusIntoNumber: a minus is its own token, so signed values and binary minus share one shape.
func TestShapeNeverFoldsMinusIntoNumber(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt, want string }{
		{"unary minus before a number", "SELECT -1", "select - ?"},
		{"unary minus with a space after", "SELECT - 1", "select - ?"},
		{"unary minus after an operator", "SELECT x FROM t WHERE a = -1", "select x from t where a = - ?"},
		{"unary minus after a keyword", "SELECT x FROM t WHERE x BETWEEN -2 AND 3", "select x from t where x between - ? and ?"},
		{"unary minus before a hex literal", "SELECT -0x1F", "select - ?"},
		{"unary minus before a bit literal", "SELECT -b'101'", "select - ?"},
		{"binary minus with no spaces", "SELECT a-1 FROM t", "select a - ? from t"},
		{"binary minus with a space before", "SELECT a -1 FROM t", "select a - ? from t"},
		{"binary minus with spaces", "SELECT a - 1 FROM t", "select a - ? from t"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Shape(tc.stmt)
			if err != nil || got != tc.want {
				t.Errorf("Shape(%q) = %q, %v; want %q", tc.stmt, got, err, tc.want)
			}
		})
	}
}

// TestShapeRefusesCommentForms: each comment form is refused with an error naming it, never skipped, so the shape never hides text the engine may read.
func TestShapeRefusesCommentForms(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt, form string }{
		{"block comment", "SELECT /* c */ 1", "block comment"},
		{"executable comment", "SELECT /*! x */ 1", "block comment"},
		{"hash comment", "SELECT 1 # c", "hash comment"},
		{"line comment before a space", "SELECT 1 -- c", "line comment"},
		{"line comment before a tab", "SELECT 1 --\tx", "line comment"},
		{"line comment before a control byte", "SELECT 1 --\x01x", "line comment"},
		{"line comment before DEL", "SELECT 1 --\x7fx", "line comment"},
		{"line comment at end of input", "SELECT 1 --", "line comment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Shape(tc.stmt)
			if err == nil || !strings.Contains(err.Error(), tc.form) {
				t.Errorf("Shape(%q) = %q, %v; want an error naming %q", tc.stmt, got, err, tc.form)
			}
		})
	}
}

// TestShapeKeepsTextThatIsNotAComment: comment markers and question marks inside quotes, and a double dash before a non-space byte, are kept.
func TestShapeKeepsTextThatIsNotAComment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt, want string }{
		{"markers inside quotes", "SELECT 'x -- y', \"# z\", `a/*b` FROM t", "select ? , ? , `a/*b` from t"},
		{"question mark inside quotes", "SELECT '?'", "select ?"},
		{"double dash before a letter", "SELECT 1--x", "select ? - - x"},
		{"double dash before a digit", "SELECT 1--1", "select ? - - ?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Shape(tc.stmt)
			if err != nil || got != tc.want {
				t.Errorf("Shape(%q) = %q, %v; want %q", tc.stmt, got, err, tc.want)
			}
		})
	}
}

// TestShapeRefusesBareQuestionMark: a ? outside quotes is refused, since it would share the shape of a literal.
func TestShapeRefusesBareQuestionMark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt string }{
		{"placeholder in a where clause", "SELECT id FROM t WHERE id = ?"},
		{"question mark alone", "?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Shape(tc.stmt)
			if err == nil || !strings.Contains(err.Error(), "bare ?") {
				t.Errorf("Shape(%q) = %q, %v; want an error naming a bare ?", tc.stmt, got, err)
			}
		})
	}
}

// TestShapeRefusesEmptyStatement: a statement with no tokens is refused, not given an empty shape.
func TestShapeRefusesEmptyStatement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt string }{
		{"whitespace only", " \t\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Shape(tc.stmt)
			if err == nil || !strings.Contains(err.Error(), "empty statement") {
				t.Errorf("Shape(%q) = %q, %v; want an error naming an empty statement", tc.stmt, got, err)
			}
		})
	}
}

// TestShapeRefusesUnterminatedQuote: an unclosed quote is refused, and a doubled or backslash-escaped quote does not close it.
func TestShapeRefusesUnterminatedQuote(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt string }{
		{"single quote", "SELECT 'abc"},
		{"double quote", `SELECT "abc`},
		{"backtick", "SELECT `abc"},
		{"doubled quote at the end", "SELECT 'a''"},
		{"backslash escapes the closing quote", `SELECT 'a\'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Shape(tc.stmt)
			if err == nil || !strings.Contains(err.Error(), "unterminated quote") {
				t.Errorf("Shape(%q) = %q, %v; want an error naming an unterminated quote", tc.stmt, got, err)
			}
		})
	}
}

// TestShapeKeepsTableNames: a table name keeps its text, lowercased, and a database qualifier reduces to ?db, so the shape names the table a statement reads.
func TestShapeKeepsTableNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt, want string }{
		{"qualified pair", "SELECT * FROM `hq`.`issues`", "select * from ?db . `issues`"},
		{"table name is lowercased", "SELECT * FROM `hq`.`Issues`", "select * from ?db . `issues`"},
		{"spaces around the dot", "SELECT * FROM `hq` . `issues`", "select * from ?db . `issues`"},
		{"lone backtick column keeps its text", "SELECT `Id` FROM t", "select `id` from t"},
		{"doubled backtick inside a name stays", "SELECT `a``b` FROM t", "select `a``b` from t"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Shape(tc.stmt)
			if err != nil || got != tc.want {
				t.Errorf("Shape(%q) = %q, %v; want %q", tc.stmt, got, err, tc.want)
			}
		})
	}
}

// TestShapeSharesShapeAcrossDatabases: two databases that hold the same table share one shape, and that shape names the table.
func TestShapeSharesShapeAcrossDatabases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, a, b, want string }{
		{"two databases, one table", "SELECT * FROM `hq`.`issues`", "SELECT * FROM `rig`.`issues`", "select * from ?db . `issues`"},
		{"spaces around the dot", "SELECT * FROM `hq` . `issues`", "SELECT * FROM `hq`.`issues`", "select * from ?db . `issues`"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a, errA := Shape(tc.a)
			b, errB := Shape(tc.b)
			if errA != nil || errB != nil || a != tc.want || b != tc.want {
				t.Errorf("Shape(%q) = %q, %v; Shape(%q) = %q, %v; want both %q", tc.a, a, errA, tc.b, b, errB, tc.want)
			}
		})
	}
}

// TestShapeDiffersForOtherTables: another table in the same database, a system table, and an unquoted dotted name never share a shape with `hq`.`issues`.
func TestShapeDiffersForOtherTables(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt string }{
		{"another table in the same database", "SELECT * FROM `hq`.`wisps`"},
		{"system table, backticks", "SELECT * FROM `mysql`.`user`"},
		{"system table, unquoted", "SELECT * FROM mysql.user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Shape(tc.stmt)
			want, errWant := Shape("SELECT * FROM `hq`.`issues`")
			if err != nil || errWant != nil || got == want {
				t.Errorf("Shape(%q) = %q, %v; want a shape other than %q, %v", tc.stmt, got, err, want, errWant)
			}
		})
	}
}

// TestInCatalogAdmitsEveryExemplar: each catalog exemplar, inlined, is in the catalog.
func TestInCatalogAdmitsEveryExemplar(t *testing.T) {
	t.Parallel()
	for i, q := range catalogExemplars() {
		stmt, err := q.Inline()
		if err != nil {
			t.Fatalf("exemplar %d: Inline: %v", i, err)
		}
		if err := InCatalog(stmt); err != nil {
			t.Errorf("InCatalog(%q) = %v; want nil", stmt, err)
		}
	}
}

// TestInCatalogAdmitsOtherArgumentsOfACatalogConstructor: the same constructor with other literals, another database name or another list length builds a statement in the catalog.
func TestInCatalogAdmitsOtherArgumentsOfACatalogConstructor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		q    Query
	}{
		{"another database for TableRowCount", TableRowCount("rigb", "issues")},
		{"another table the constructor names", TableRowCount("hq", "wisps")},
		{"other literals for LabelPresent", LabelPresent("gt-9", "other")},
		{"quote inside a literal", LabelPresent("it's", "x")},
		{"three parents for ChildStatuses", ChildStatuses("a", "b", "c")},
		{"three issues for CommentsOf", CommentsOf([]string{"x", "y", "z"})},
		{"RigHeads with another database name", RigHeads([]string{"rigb"})},
		{"RigHeads with three databases", RigHeads([]string{"gastown", "rigb", "hq"})},
		{"other labels and a third label for WispsWithLabels", WispsWithLabels([]string{"gate", "x", "y"})},
		{"other labels and statuses for PreloadedBeads", PreloadedBeads([]string{"gate", "x", "y"}, []string{"closed"})},
		{"other bounds for JournalTail", JournalTail(42, 5)},
		{"other id for ExternalMoleculesAttachedTo", ExternalMoleculesAttachedTo("gt_9")},
		{"other id, direction and type for RawDeps", RawDeps("gt-9", "down", "parent-child")},
		{"other database and prefix for BackupIssues", BackupIssues("rigb", true, []string{"x_"})},
		{"other database for BackupTable", BackupTable("rigb", "events")},
		{"other since for BackupEvents", BackupEvents("rigb", "2026-01-02T03:04:05Z")},
		{"other since for BackupEventsCut", BackupEventsCut("rigb", "2026-01-02T03:04:05Z")},
		{"other page for BackupEventsPage", BackupEventsPage("rigb", "2026-01-02 03:04:05", "0c7d9e2a-5b1f-4e8a-9d3c-6a2b1f0e4d7c", 5)},
		{"other page for BackupEventsPageCut", BackupEventsPageCut("rigb", "2026-01-02 03:04:05", "0c7d9e2a-5b1f-4e8a-9d3c-6a2b1f0e4d7c", 5)},
		{"other page for BackupEventsPageSizes", BackupEventsPageSizes("rigb", "2026-01-02 03:04:05", "0c7d9e2a-5b1f-4e8a-9d3c-6a2b1f0e4d7c", 5)},
		{"other page for BackupEventsPageCutSizes", BackupEventsPageCutSizes("rigb", "2026-01-02 03:04:05", "0c7d9e2a-5b1f-4e8a-9d3c-6a2b1f0e4d7c", 5)},
		{"other database for BackupEventsLast", BackupEventsLast("rigb")},
		{"other database for BackupEventsColumns", BackupEventsColumns("rigb")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stmt, err := tc.q.Inline()
			if err != nil {
				t.Fatalf("Inline: %v", err)
			}
			if err := InCatalog(stmt); err != nil {
				t.Errorf("InCatalog(%q) = %v; want nil", stmt, err)
			}
		})
	}
}

// TestInCatalogRefusesOutsideTheCatalog: a read-only statement that no constructor builds is refused with ErrNotInCatalog.
func TestInCatalogRefusesOutsideTheCatalog(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt string }{
		{"a read gastown never sends", "SELECT id FROM issues"},
		{"a constant select", "SELECT 1"},
		{"system table, backticks, count", "SELECT COUNT(*) AS cnt FROM `mysql`.`user`"},
		{"system table, backticks, star", "SELECT * FROM `mysql`.`user`"},
		{"system table, unquoted", "SELECT * FROM mysql.user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := InCatalog(tc.stmt); !errors.Is(err, ErrNotInCatalog) {
				t.Errorf("InCatalog(%q) = %v; want ErrNotInCatalog", tc.stmt, err)
			}
		})
	}
}

// TestInCatalogRefusesATableOutsideTheConstructorSet: TableRowCount names only issues and wisps, so the same constructor with dependencies builds a statement the catalog refuses.
func TestInCatalogRefusesATableOutsideTheConstructorSet(t *testing.T) {
	t.Parallel()
	stmt, err := TableRowCount("rigb", "dependencies").Inline()
	if err != nil {
		t.Fatalf("Inline: %v", err)
	}
	if err := InCatalog(stmt); !errors.Is(err, ErrNotInCatalog) {
		t.Errorf("InCatalog(%q) = %v; want ErrNotInCatalog", stmt, err)
	}
}

// TestInCatalogRefusesRigHeadsLookAlikes: a statement that reads a system variable, names a variable twice, has no group to rebuild from, carries a clause after a valid RigHeads text, or mixes a valid group with a hyphenated database is refused with ErrNotInCatalog, since only the exact RigHeads text is admitted.
func TestInCatalogRefusesRigHeadsLookAlikes(t *testing.T) {
	t.Parallel()
	rigHeads, err := RigHeads([]string{"gastown"}).Inline()
	if err != nil {
		t.Fatalf("Inline: %v", err)
	}
	for _, tc := range []struct{ name, stmt string }{
		{"RigHeads group beside another system variable", "SELECT @@gastown_head AS gastown_head, @@datadir AS datadir_working"},
		{"system variable alone", "SELECT @@hostname"},
		{"RigHeads text with one database named twice", "SELECT @@gastown_head AS gastown_head, @@gastown_working AS gastown_working, @@gastown_head AS gastown_head, @@gastown_working AS gastown_working"},
		{"RigHeads text with a UNION appended", rigHeads + " UNION SELECT user FROM mysql.user"},
		{"RigHeads text with a statement appended", rigHeads + "; DROP TABLE issues"},
		{"valid group mixed with a hyphenated database", "SELECT @@gastown_head AS gastown_head, @@gastown_working AS gastown_working, @@a-b_head AS a-b_head, @@a-b_working AS a-b_working"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := InCatalog(tc.stmt); !errors.Is(err, ErrNotInCatalog) {
				t.Errorf("InCatalog(%q) = %v; want ErrNotInCatalog", tc.stmt, err)
			}
		})
	}
}

// TestInCatalogRefusesARigHeadsOverTheLimit: RigHeads refuses more than RigHeadLimit databases, so a text naming one more is refused with ErrNotInCatalog, and a text of exactly RigHeadLimit databases is admitted.
func TestInCatalogRefusesARigHeadsOverTheLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		count int
		admit bool
	}{
		{"one database over the limit", RigHeadLimit + 1, false},
		{"exactly the limit", RigHeadLimit, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			groups := make([]string, 0, tc.count)
			for i := 1; i <= tc.count; i++ {
				db := fmt.Sprintf("n%d", i)
				groups = append(groups, "@@"+db+"_head AS "+db+"_head, @@"+db+"_working AS "+db+"_working")
			}
			stmt := "SELECT " + strings.Join(groups, ", ")
			err := InCatalog(stmt)
			if tc.admit {
				if err != nil {
					t.Errorf("InCatalog(%d databases) = %v; want nil", tc.count, err)
				}
			} else if !errors.Is(err, ErrNotInCatalog) {
				t.Errorf("InCatalog(%d databases) = %v; want ErrNotInCatalog", tc.count, err)
			}
		})
	}
}

// TestInCatalogRefusesACommentedStatement: an exemplar followed by a comment is refused with ErrNotInCatalog, and the error carries Shape's refusal of the comment.
func TestInCatalogRefusesACommentedStatement(t *testing.T) {
	t.Parallel()
	base, err := TableProbe("events").Inline()
	if err != nil {
		t.Fatalf("Inline: %v", err)
	}
	for _, tc := range []struct{ name, suffix, form string }{
		{"line comment", " -- c", "line comment"},
		{"block comment", " /* c */", "block comment"},
		{"hash comment", " # c", "hash comment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stmt := base + tc.suffix
			if err := InCatalog(stmt); !errors.Is(err, ErrNotInCatalog) || !strings.Contains(err.Error(), tc.form) {
				t.Errorf("InCatalog(%q) = %v; want ErrNotInCatalog naming a %s", stmt, err, tc.form)
			}
		})
	}
}

// TestInCatalogRefusesWhatShapeRefuses: an empty statement and a bare ? have no shape, so they are refused with ErrNotInCatalog.
func TestInCatalogRefusesWhatShapeRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt string }{
		{"empty statement", " \t\n"},
		{"bare question mark", "SELECT id FROM issues WHERE id = ?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := InCatalog(tc.stmt); !errors.Is(err, ErrNotInCatalog) {
				t.Errorf("InCatalog(%q) = %v; want ErrNotInCatalog", tc.stmt, err)
			}
		})
	}
}

// TestAdmitShapeRefusesEveryStatementWhenTheCatalogDoesNotBuild: a catalog whose exemplars fail to build refuses a statement the catalog would otherwise admit.
func TestAdmitShapeRefusesEveryStatementWhenTheCatalogDoesNotBuild(t *testing.T) {
	t.Parallel()
	broken := func() (map[string]bool, error) { return nil, errors.New("exemplar 0 does not build") }
	stmt := "SHOW DATABASES"
	if err := admitShape(broken, stmt); !errors.Is(err, ErrNotInCatalog) || !strings.Contains(err.Error(), "does not build") {
		t.Errorf("admitShape(broken, %q) = %v; want ErrNotInCatalog naming the build error", stmt, err)
	}
}

// TestBuildCatalogRefusesABrokenExemplar: an exemplar that does not build, or whose shape Shape refuses, makes the catalog an error, so no statement is admitted.
func TestBuildCatalogRefusesABrokenExemplar(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		q    Query
		want string
	}{
		{"identifier that does not build", TableProbe("bad name"), "invalid identifier"},
		{"statement whose shape Shape refuses", Query{text: "SELECT 1 -- c"}, "line comment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			shapes, err := buildCatalog([]Query{tc.q})
			if err == nil || shapes != nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("buildCatalog = %v, %v; want no set and an error naming %q", shapes, err, tc.want)
			}
		})
	}
}
