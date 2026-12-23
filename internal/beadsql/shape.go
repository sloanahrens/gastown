package beadsql

import (
	"errors"
	"fmt"
	"strings"
)

// tokKind tells the parts of a shape apart: placeholders take part in the
// IN-list reduction, and a space is a run of whitespace.
type tokKind int

const (
	tokWord  tokKind = iota // a word, a punctuation byte or a kept run of text
	tokSpace                // a run of whitespace, shown as one space
	tokLit                  // a literal, shown as ?
	tokIdent                // a backtick identifier, shown as ?id
)

type token struct {
	kind tokKind
	text string
}

// Shape returns stmt with each value reduced to a placeholder and its case and
// whitespace normalized, or an error for a comment, a bare ? or an unterminated
// quote.
func Shape(stmt string) (string, error) {
	toks, err := scan(stmt)
	if err != nil {
		return "", err
	}
	toks = collapseLists(toks)
	lo, hi := 0, len(toks)
	for lo < hi && toks[lo].kind == tokSpace {
		lo++
	}
	for hi > lo && toks[hi-1].kind == tokSpace {
		hi--
	}
	var b strings.Builder
	for _, t := range toks[lo:hi] {
		b.WriteString(t.text)
	}
	return b.String(), nil
}

// scan makes one left-to-right pass over s and returns its tokens.
func scan(s string) ([]token, error) {
	var toks []token
	for i := 0; i < len(s); {
		if end := literalEnd(s, i, toks); end > 0 {
			toks = append(toks, token{kind: tokLit, text: "?"})
			i = end
			continue
		}
		c := s[i]
		switch {
		case isSpace(c):
			// Spacing is kept as written: a run is one space, and no space is
			// added or removed, since the catalog spells "= ?" with its spaces.
			j := i
			for j < len(s) && isSpace(s[j]) {
				j++
			}
			toks = append(toks, token{kind: tokSpace, text: " "})
			i = j
		case c == '/' && at(s, i+1) == '*':
			return nil, commentError("block comment", i)
		case c == '#':
			return nil, commentError("hash comment", i)
		case c == '-' && at(s, i+1) == '-' && lineCommentAt(s, i+2):
			return nil, commentError("line comment", i)
		case c == '?':
			return nil, errors.New("beadsql.Shape: a bare ? is not a catalog statement")
		case c == '\'' || c == '"':
			end, err := closeQuote(s, i)
			if err != nil {
				return nil, err
			}
			toks = append(toks, token{kind: tokLit, text: "?"})
			i = end
		case c == '`':
			end, err := closeQuote(s, i)
			if err != nil {
				return nil, err
			}
			toks = append(toks, token{kind: tokIdent, text: "?id"})
			i = end
		case isWordStart(c):
			j := i
			for j < len(s) && isWordByte(s[j]) {
				j++
			}
			toks = append(toks, token{kind: tokWord, text: asciiLower(s[i:j])})
			i = j
		default:
			toks = append(toks, token{kind: tokWord, text: string(c)})
			i++
		}
	}
	return toks, nil
}

// closeQuote returns the index just past the quote that closes the span
// opened at s[open]. Backslash escapes apply outside backticks, and a doubled
// quote stands for itself.
func closeQuote(s string, open int) (int, error) {
	q := s[open]
	for i := open + 1; i < len(s); i++ {
		switch {
		case s[i] == '\\' && q != '`' && i+1 < len(s):
			i++
		case s[i] == q && i+1 < len(s) && s[i+1] == q:
			i++
		case s[i] == q:
			return i + 1, nil
		}
	}
	return 0, fmt.Errorf("beadsql.Shape: unterminated quote at byte %d", open)
}

// literalEnd returns the index just past the literal that starts at s[i], with
// a unary sign before it if one is there, or 0 when no literal starts at i.
func literalEnd(s string, i int, toks []token) int {
	if (s[i] == '-' || s[i] == '+') && unaryAt(toks) {
		return unsignedLiteralEnd(s, i+1)
	}
	return unsignedLiteralEnd(s, i)
}

// unsignedLiteralEnd returns the index just past the literal that starts at
// s[i] without a sign: a hexadecimal or bit literal, read to the end of its
// digits, or a decimal number.
func unsignedLiteralEnd(s string, i int) int {
	c, next := at(s, i), at(s, i+1)
	if c == '0' && (next == 'x' || next == 'X') && isHexDigit(at(s, i+2)) {
		return digitRunEnd(s, i+2, isHexDigit)
	}
	if c == '0' && (next == 'b' || next == 'B') && isBitDigit(at(s, i+2)) {
		return digitRunEnd(s, i+2, isBitDigit)
	}
	if (c == 'x' || c == 'X') && next == '\'' {
		return quotedDigitsEnd(s, i+1, isHexDigit)
	}
	if (c == 'b' || c == 'B') && next == '\'' {
		return quotedDigitsEnd(s, i+1, isBitDigit)
	}
	if startsNumber(s, i) {
		return decimalEnd(s, i)
	}
	return 0
}

// decimalEnd returns the index just past the decimal number that starts at
// s[i]: digits, an optional fraction and an optional exponent.
func decimalEnd(s string, i int) int {
	j := digitRunEnd(s, i, isDigit)
	if at(s, j) == '.' && isDigit(at(s, j+1)) {
		j = digitRunEnd(s, j+1, isDigit)
	}
	if e := at(s, j); e == 'e' || e == 'E' {
		k := j + 1
		if at(s, k) == '+' || at(s, k) == '-' {
			k++
		}
		if isDigit(at(s, k)) {
			j = digitRunEnd(s, k, isDigit)
		}
	}
	return j
}

// quotedDigitsEnd returns the index just past the quote that closes the span
// opened at s[open], when every byte between the quotes is a digit, and 0
// otherwise.
func quotedDigitsEnd(s string, open int, digit func(byte) bool) int {
	j := digitRunEnd(s, open+1, digit)
	if at(s, j) == '\'' {
		return j + 1
	}
	return 0
}

// digitRunEnd returns the index just past the run of digit bytes that starts at
// s[i].
func digitRunEnd(s string, i int, digit func(byte) bool) int {
	for i < len(s) && digit(s[i]) {
		i++
	}
	return i
}

// unaryAt reports whether a sign written after toks is unary: the statement
// opens, or the sign follows an operator, an opening parenthesis, a comma or a
// keyword that a value can follow.
func unaryAt(toks []token) bool {
	for k := len(toks) - 1; k >= 0; k-- {
		prev := toks[k]
		if prev.kind == tokSpace {
			continue
		}
		if prev.kind != tokWord {
			return false
		}
		return signKeywords[prev.text] || (len(prev.text) == 1 && strings.Contains(signContext, prev.text))
	}
	return true
}

// signContext holds the single-byte tokens after which a sign is unary.
const signContext = "=<>!+-*/%(,&|^~:"

// signKeywords are the words after which a sign is unary, so "-1" after one of
// them is a literal, as it is after an operator.
var signKeywords = wordSet("all and any as between by case distinct else escape exists having in interval is like limit mod div not offset on or regexp return returning select set then values when where xor")

func wordSet(words string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(words) {
		set[w] = true
	}
	return set
}

// collapseLists reduces each parenthesized run of placeholders, separated by
// commas, to (?...), so an IN list of any length has one shape.
func collapseLists(toks []token) []token {
	out := make([]token, 0, len(toks))
	for i := 0; i < len(toks); {
		if end, ok := placeholderList(toks, i); ok {
			out = append(out, token{kind: tokWord, text: "(?...)"})
			i = end
			continue
		}
		out = append(out, toks[i])
		i++
	}
	return out
}

// placeholderList reports whether toks[i:] opens a run of one or more
// placeholders separated by commas, and returns the index just past its ")".
func placeholderList(toks []token, i int) (int, bool) {
	if !isText(toks, i, "(") {
		return 0, false
	}
	j := skipSpace(toks, i+1)
	for {
		if !isPlaceholder(toks, j) {
			return 0, false
		}
		j = skipSpace(toks, j+1)
		switch {
		case isText(toks, j, ")"):
			return j + 1, true
		case isText(toks, j, ","):
			j = skipSpace(toks, j+1)
		default:
			return 0, false
		}
	}
}

func isText(toks []token, i int, text string) bool {
	return i < len(toks) && toks[i].kind == tokWord && toks[i].text == text
}

func isPlaceholder(toks []token, i int) bool {
	return i < len(toks) && (toks[i].kind == tokLit || toks[i].kind == tokIdent)
}

func skipSpace(toks []token, i int) int {
	for i < len(toks) && toks[i].kind == tokSpace {
		i++
	}
	return i
}

func commentError(form string, i int) error {
	return fmt.Errorf("beadsql.Shape: refused a %s at byte %d: the engine may read it differently", form, i)
}

// at returns s[i], or 0 past the end of s.
func at(s string, i int) byte {
	if i < len(s) {
		return s[i]
	}
	return 0
}

// lineCommentAt reports whether the "--" that ends just before s[i] opens a line
// comment. MySQL and Dolt read it as one when a space, a control byte or the end
// of s follows.
func lineCommentAt(s string, i int) bool {
	c := at(s, i)
	return i >= len(s) || c <= 0x20 || c == 0x7f
}

// startsNumber reports whether a number starts at s[i]: a digit, or a dot
// followed by a digit.
func startsNumber(s string, i int) bool {
	return isDigit(at(s, i)) || (at(s, i) == '.' && isDigit(at(s, i+1)))
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

func isHexDigit(c byte) bool {
	return isDigit(c) || ('a' <= c && c <= 'f') || ('A' <= c && c <= 'F')
}

func isBitDigit(c byte) bool { return c == '0' || c == '1' }

func isWordStart(c byte) bool {
	return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || c == '_' || c == '$' || c >= 0x80
}

func isWordByte(c byte) bool { return isWordStart(c) || isDigit(c) }

// asciiLower lowercases the ASCII letters of s and leaves other bytes alone.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
