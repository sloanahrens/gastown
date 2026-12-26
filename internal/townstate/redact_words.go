package townstate

import (
	"bytes"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/config"
)

// redactUnit is one input unit: a plain character or a whole JSON escape, with
// its raw byte offset, its decoded byte offset and the character it decodes to.
type redactUnit struct {
	start, decStart int
	r               rune
}

// redactUnits splits data into units and returns them with the decoded text.
// A plain character is one whole UTF-8 sequence, so blanking never cuts one; an
// invalid byte is its own unit and decodes to utf8.RuneError, never a stop.
func redactUnits(data []byte) ([]redactUnit, string) {
	var units []redactUnit
	var b strings.Builder
	add := func(start int, r rune) {
		units = append(units, redactUnit{start: start, decStart: b.Len(), r: r})
		b.WriteRune(r)
	}
	for i := 0; i < len(data); {
		if data[i] != '\\' || i+1 >= len(data) {
			r, n := utf8.DecodeRune(data[i:])
			add(i, r)
			i += n
			continue
		}
		if data[i+1] == 'u' && i+5 < len(data) {
			if v, err := strconv.ParseUint(string(data[i+2:i+6]), 16, 32); err == nil {
				add(i, rune(v))
				i += 6
				continue
			}
			add(i, 'u')
			i += 2
			continue
		}
		c := data[i+1]
		r := rune(c)
		if j := strings.IndexByte("bfnrt", c); j >= 0 {
			r = rune("\b\f\n\r\t"[j])
		}
		add(i, r)
		i += 2
	}
	return units, b.String()
}

// redactStarts appends the byte offset in s of each word that any valueShapeSplits
// split or the token-character pass flags (gt-bhimcy, gt-sxrzjo).
func redactStarts(s string, starts []int) []int {
	for _, split := range valueShapeSplits {
		start := -1
		for i, r := range s {
			if split(r) {
				if start >= 0 {
					if config.LooksLikeSecret("", s[start:i]) {
						starts = append(starts, start)
					}
					start = -1
				}
				continue
			}
			if start < 0 {
				start = i
			}
		}
		if start >= 0 && config.LooksLikeSecret("", s[start:]) {
			starts = append(starts, start)
		}
	}
	for _, w := range valueShapeWords(s) {
		if config.LooksLikeSecret("", w.text) {
			starts = append(starts, w.start)
		}
	}
	return starts
}

// redactStop reports whether r ends a token-shaped word's blanking span.
func redactStop(r rune) bool {
	return unicode.IsSpace(r) || r == '"' || r == '\''
}

// redactGlue reports whether r stays inside a blanked span: a token byte, a
// split character, or an invalid UTF-8 byte.
func redactGlue(r rune) bool {
	if redactStop(r) {
		return false
	}
	if r == utf8.RuneError || r < utf8.RuneSelf && strings.IndexByte(valueShapeTokenBytes, byte(r)) >= 0 {
		return true
	}
	for _, split := range valueShapeSplits {
		if split(r) {
			return true
		}
	}
	return false
}

// redactUnitAt returns the index of the unit holding byte off of the raw input
// (raw) or of the decoded text.
func redactUnitAt(units []redactUnit, off int, raw bool) int {
	at := func(u redactUnit) int {
		if raw {
			return u.start
		}
		return u.decStart
	}
	return sort.Search(len(units), func(i int) bool { return at(units[i]) > off }) - 1
}

// RedactShapedWords returns a copy of data with each token-shaped word and the
// token or split characters following it blanked to redactedMarker and every
// other byte kept, never cutting an escape or a multi-byte UTF-8 character.
func RedactShapedWords(data []byte) []byte {
	units, dec := redactUnits(data)
	if len(units) == 0 {
		return []byte{}
	}
	var starts []int
	for _, off := range redactStarts(dec, nil) {
		starts = append(starts, redactUnitAt(units, off, false))
	}
	for _, off := range redactStarts(string(data), nil) {
		starts = append(starts, redactUnitAt(units, off, true))
	}
	slices.Sort(starts)
	var out bytes.Buffer
	next := 0
	for _, s := range starts {
		if units[s].start < next {
			continue
		}
		k := s + 1
		for k < len(units) && redactGlue(units[k].r) {
			k++
		}
		out.Write(data[next:units[s].start])
		out.WriteString(redactedMarker)
		next = len(data)
		if k < len(units) {
			next = units[k].start
		}
	}
	out.Write(data[next:])
	return out.Bytes()
}
