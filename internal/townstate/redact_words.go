package townstate

import (
	"bytes"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/steveyegge/gastown/internal/config"
)

// redactUnit is one input unit: a plain byte or a whole JSON escape, with the
// raw byte span and the decoded character it stands for.
type redactUnit struct {
	start, end int
	r          rune
}

// redactUnits splits data into units and returns them with the decoded text and
// maps from each decoded and raw byte offset to its unit index.
func redactUnits(data []byte) (units []redactUnit, dec string, decOf, rawOf []int) {
	var b strings.Builder
	add := func(start, end int, r rune) {
		i := len(units)
		units = append(units, redactUnit{start, end, r})
		for j := start; j < end; j++ {
			rawOf = append(rawOf, i)
		}
		n := b.Len()
		b.WriteRune(r)
		for j := n; j < b.Len(); j++ {
			decOf = append(decOf, i)
		}
	}
	for i := 0; i < len(data); {
		switch {
		case data[i] != '\\' || i+1 >= len(data):
			add(i, i+1, rune(data[i]))
			i++
		case data[i+1] == 'u' && i+5 < len(data):
			if v, err := strconv.ParseUint(string(data[i+2:i+6]), 16, 32); err == nil {
				add(i, i+6, rune(v))
				i += 6
				continue
			}
			add(i, i+2, 'u')
			i += 2
		default:
			c := data[i+1]
			r := rune(c)
			if j := strings.IndexByte("bfnrt", c); j >= 0 {
				r = rune("\b\f\n\r\t"[j])
			}
			add(i, i+2, r)
			i += 2
		}
	}
	return units, b.String(), decOf, rawOf
}

// redactStarts appends the unit index of each word of s that any valueShapeSplits
// split or the token-character pass flags; of maps each byte of s to its unit.
func redactStarts(s string, of, starts []int) []int {
	for _, split := range valueShapeSplits {
		start := -1
		for i, r := range s {
			if split(r) {
				if start >= 0 {
					if config.LooksLikeSecret("", s[start:i]) {
						starts = append(starts, of[start])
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
			starts = append(starts, of[start])
		}
	}
	for _, w := range valueShapeWords(s) {
		if config.LooksLikeSecret("", w.text) {
			starts = append(starts, of[w.start])
		}
	}
	return starts
}

// redactStop reports whether r ends a token-shaped word's blanking span.
func redactStop(r rune) bool {
	return unicode.IsSpace(r) || r == '"' || r == '\''
}

// RedactShapedWords returns a copy of data with each token-shaped word blanked
// to redactedMarker and every other byte kept, never cutting a JSON escape.
func RedactShapedWords(data []byte) []byte {
	units, dec, decOf, rawOf := redactUnits(data)
	if len(units) == 0 {
		return []byte{}
	}
	starts := redactStarts(dec, decOf, nil)
	starts = redactStarts(string(data), rawOf, starts)
	slices.Sort(starts)
	var out bytes.Buffer
	next := 0
	for _, s := range starts {
		if units[s].start < next {
			continue
		}
		k := s + 1
		for k < len(units) && !redactStop(units[k].r) {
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
