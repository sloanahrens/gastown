package beadsql

import (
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

// Shape returns the shape of stmt: quoted text becomes ?, a backtick
// identifier ?id, a number ?, a run of whitespace one space, a parenthesized
// run of placeholders (?...), and everything else lowercased. Statements that
// differ only in their values have one shape. Shape refuses a comment and an
// unterminated quote, since the engine may read their text differently from
// this scan. It is pure, and it is not a security check by itself.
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
		c := s[i]
		switch {
		case isSpace(c):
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
		case c == '-' && at(s, i+1) == '-' && (i+2 == len(s) || isSpace(s[i+2])):
			return nil, commentError("line comment", i)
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
		case startsNumber(s, i):
			toks = append(toks, token{kind: tokLit, text: "?"})
			i = numberEnd(s, i)
		case (c == '-' || c == '+') && startsNumber(s, i+1) && unaryAt(toks):
			toks = append(toks, token{kind: tokLit, text: "?"})
			i = numberEnd(s, i+1)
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

// numberEnd returns the index just past the number that starts at s[i]: digits,
// an optional fraction and an optional exponent.
func numberEnd(s string, i int) int {
	j := digitsEnd(s, i)
	if at(s, j) == '.' && isDigit(at(s, j+1)) {
		j = digitsEnd(s, j+1)
	}
	if e := at(s, j); e == 'e' || e == 'E' {
		k := j + 1
		if at(s, k) == '+' || at(s, k) == '-' {
			k++
		}
		if isDigit(at(s, k)) {
			j = digitsEnd(s, k)
		}
	}
	return j
}

// digitsEnd returns the index just past the run of digits that starts at s[i].
func digitsEnd(s string, i int) int {
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	return i
}

// unaryAt reports whether a sign written after toks is unary: the statement
// opens, or the sign follows an operator, an opening parenthesis or a comma.
func unaryAt(toks []token) bool {
	for k := len(toks) - 1; k >= 0; k-- {
		if toks[k].kind == tokSpace {
			continue
		}
		return toks[k].kind == tokWord && len(toks[k].text) == 1 && strings.Contains(signContext, toks[k].text)
	}
	return true
}

// signContext holds the single-byte tokens after which a sign is unary.
const signContext = "=<>!+-*/%(,&|^~:"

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

// startsNumber reports whether a number starts at s[i]: a digit, or a dot
// followed by a digit.
func startsNumber(s string, i int) bool {
	return isDigit(at(s, i)) || (at(s, i) == '.' && isDigit(at(s, i+1)))
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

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
