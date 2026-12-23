package beadsql

import (
	"strings"
	"testing"
)

// TestShapeReducesValuesToPlaceholders: a literal, a number, a backtick
// identifier and an IN list of any length each reduce to a placeholder.
// Without the reduction the want column is not what Shape returns.
func TestShapeReducesValuesToPlaceholders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt, want string }{
		{"literal and number", "SELECT id FROM issues WHERE id = 'gt-1' AND priority = 2",
			"select id from issues where id = ? and priority = ?"},
		{"in list of one", "SELECT id FROM issues WHERE id IN ('gt-1')",
			"select id from issues where id in (?...)"},
		{"in list of five", "SELECT id FROM issues WHERE id IN ('a', 'b', 'c', 'd', 'e')",
			"select id from issues where id in (?...)"},
		{"backtick identifiers", "SELECT * FROM `hq`.`issues`", "select * from ?id.?id"},
		{"numbers with sign, fraction and exponent", "SELECT 1, 1.5, 2e3, -4, x = -2",
			"select ?, ?, ?, ?, x = ?"},
		{"digits inside an identifier stay", "SELECT col2 FROM t1 WHERE a = 'x'",
			"select col2 from t1 where a = ?"},
		{"doubled and backslash escapes", `SELECT 'it''s', "a\"b", 'c\'d'`, "select ?, ?, ?"},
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

// TestShapeOneShapeForOneStatementText: statements that differ only in their
// values, or in the length of an IN list, share one shape.
func TestShapeOneShapeForOneStatementText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, a, b string }{
		{"literal values", "SELECT * FROM issues WHERE id = 'gt-1'", "SELECT * FROM issues WHERE id = 'gt-2'"},
		{"in list lengths", "SELECT id FROM t WHERE id IN (1)", "SELECT id FROM t WHERE id IN (1, 2, 3, 4, 5)"},
		{"backtick names", "SELECT * FROM `hq`.`issues`", "SELECT * FROM `rig`.`wisps`"},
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

// TestShapeIgnoresWhitespaceAndCase: runs of whitespace of any kind, leading
// and trailing whitespace, and letter case leave the shape unchanged.
func TestShapeIgnoresWhitespaceAndCase(t *testing.T) {
	t.Parallel()
	const want = "select id from issues where id in (?...) and priority = ?"
	for _, stmt := range []string{
		"SELECT id FROM issues WHERE id IN ('a', 'b') AND priority = 2",
		"select   id\tfrom\n issues\r\nwhere  id in ('a',\t'b') and priority = 2",
		"  Select Id From ISSUES Where Id In ('x', 'y') And Priority = 9  ",
	} {
		t.Run(stmt, func(t *testing.T) {
			t.Parallel()
			got, err := Shape(stmt)
			if err != nil || got != want {
				t.Errorf("Shape(%q) = %q, %v; want %q", stmt, got, err, want)
			}
		})
	}
}

// TestShapeRefusesComment: each comment form is refused, and the error names
// the form. A comment is refused, not skipped, so the shape never hides text.
func TestShapeRefusesComment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt, form string }{
		{"block comment", "SELECT /* hi */ 1", "block comment"},
		{"executable comment", "SELECT /*! 1 */ 1", "block comment"},
		{"line comment", "SELECT 1 -- hi", "line comment"},
		{"line comment before a tab", "SELECT 1 --\tx", "line comment"},
		{"line comment at the end", "SELECT 1 --", "line comment"},
		{"hash comment", "SELECT 1 # hi", "hash comment"},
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

// TestShapeKeepsTextThatIsNotAComment: a comment marker inside quotes, or a
// double dash with no space after it, is not a comment and is not refused.
func TestShapeKeepsTextThatIsNotAComment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt, want string }{
		{"markers inside quotes", "SELECT 'x -- y', \"# z\", `a/*b` FROM t", "select ?, ?, ?id from t"},
		{"double dash without a space", "SELECT 1--1", "select ?-?"},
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

// TestShapeRefusesUnterminatedQuote: a quote, single, double or backtick, that
// is never closed is refused, and a doubled or backslash-escaped quote does
// not close it.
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
