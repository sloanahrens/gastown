package beadsql

import (
	"strings"
	"testing"
)

// TestShapeReducesValuesToPlaceholders: each literal, number, backtick
// identifier and IN list of any length becomes its placeholder, so the want
// column differs from the statement wherever a value stood.
func TestShapeReducesValuesToPlaceholders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt, want string }{
		{"literal and number", "SELECT id FROM issues WHERE id = 'gt-1' AND priority = 2",
			"select id from issues where id = ? and priority = ?"},
		{"in list of one", "SELECT id FROM issues WHERE id IN ('gt-1')",
			"select id from issues where id in ( ?... )"},
		{"in list of five", "SELECT id FROM issues WHERE id IN ('a', 'b', 'c', 'd', 'e')",
			"select id from issues where id in ( ?... )"},
		{"backtick identifiers", "SELECT * FROM `hq`.`issues`", "select * from ?id . ?id"},
		{"numbers with sign, fraction and exponent", "SELECT 1, 1.5, 2e3, -4, x = -2",
			"select ? , ? , ? , ? , x = ?"},
		{"sign after a keyword", "SELECT -1 FROM t WHERE x BETWEEN -2 AND 3",
			"select ? from t where x between ? and ?"},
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

// TestShapeReducesHexAndBitLiterals: a hexadecimal or bit literal, in either
// spelling and with or without a sign, is one placeholder. Without the
// reduction its digits would be a number followed by a word.
func TestShapeReducesHexAndBitLiterals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt string }{
		{"hex 0x", "SELECT 0x1F"},
		{"hex X quoted", "SELECT X'1F'"},
		{"hex x quoted, lowercase", "SELECT x'1f'"},
		{"bit 0b", "SELECT 0b101"},
		{"bit b quoted", "SELECT b'101'"},
		{"bit B quoted", "SELECT B'101'"},
		{"signed hex", "SELECT -0x1F"},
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

// TestShapeOneShapeForOneStatementText: statements that differ only in their
// values, in the length of an IN list, or in the spelling of a hex or bit
// literal share one shape.
func TestShapeOneShapeForOneStatementText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, a, b string }{
		{"literal values", "SELECT * FROM issues WHERE id = 'gt-1'", "SELECT * FROM issues WHERE id = 'gt-2'"},
		{"in list lengths", "SELECT id FROM t WHERE id IN (1)", "SELECT id FROM t WHERE id IN (1, 2, 3, 4, 5)"},
		{"backtick names", "SELECT * FROM `hq`.`issues`", "SELECT * FROM `rig`.`wisps`"},
		{"hex values", "SELECT 0x1F", "SELECT 0xAB"},
		{"bit values", "SELECT b'101'", "SELECT 0b011"},
		{"sign after a keyword", "SELECT 1", "SELECT -1"},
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

// TestShapeIgnoresSpacingPresence: a statement written with a space between
// two tokens, or without one, has the same shape. Each pair below differs
// only in that spacing, and each row names the shape both reduce to.
func TestShapeIgnoresSpacingPresence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt, want string }{
		{"operator with no spaces", "SELECT x FROM t WHERE a=1", "select x from t where a = ?"},
		{"operator with spaces", "SELECT x FROM t WHERE a = 1", "select x from t where a = ?"},
		{"operator with two spaces and a newline", "SELECT x FROM t WHERE a  =\n1", "select x from t where a = ?"},
		{"dot with no spaces", "SELECT a.b FROM t", "select a . b from t"},
		{"dot with spaces", "SELECT a . b FROM t", "select a . b from t"},
		{"sign after an operator, space before the digits", "SELECT x FROM t WHERE a = - 2", "select x from t where a = ?"},
		{"binary minus with no spaces", "SELECT a-1 FROM t", "select a - ? from t"},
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

// TestShapeRefusesCommentForms: each comment form is refused with an error
// that names it. A comment is refused, not skipped, so the shape never hides
// text the engine may read.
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

// TestShapeKeepsTextThatIsNotAComment: a comment marker or a question mark
// inside quotes is text, and a double dash before a non-space byte is two
// minus signs. None of them is refused.
func TestShapeKeepsTextThatIsNotAComment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stmt, want string }{
		{"markers inside quotes", "SELECT 'x -- y', \"# z\", `a/*b` FROM t", "select ? , ? , ?id from t"},
		{"question mark inside quotes", "SELECT '?'", "select ?"},
		{"double dash before a letter", "SELECT 1--x", "select ? - - x"},
		{"double dash before a digit", "SELECT 1--1", "select ? - ?"},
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

// TestShapeRefusesBareQuestionMark: a ? outside quotes is refused, since it
// would share the shape of a literal.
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
