// Package icuprobe holds the icu4c include-path probe, apart from internal/cmd
// so the Mac test run (hq-9j7ds) can run its tests with only a C++ compiler,
// without internal/cmd's Docker-requiring TestMain.
package icuprobe

import "strings"

// header is the ICU header Dolt's go-icu-regex dependency includes from C++; the
// probe compiles a translation unit that includes it.
const header = "<unicode/regex.h>"

// shellSplit splits s like cmd/go's shellQuotedSplit: runs of unquoted
// whitespace separate fields; single and double quotes group, with backslash
// escapes inside double quotes.
func shellSplit(s string) []string {
	var fields []string
	var cur strings.Builder
	inField := false
	i := 0
	for i < len(s) {
		switch c := s[i]; c {
		case ' ', '\t':
			if inField {
				fields = append(fields, cur.String())
				cur.Reset()
				inField = false
			}
			i++
		case '"':
			inField = true
			i++
			for i < len(s) && s[i] != '"' {
				if s[i] == '\\' && i+1 < len(s) {
					if n := s[i+1]; n == '"' || n == '\\' {
						cur.WriteByte(n)
						i += 2
						continue
					}
				}
				cur.WriteByte(s[i])
				i++
			}
			if i < len(s) {
				i++ // closing quote
			}
		case '\'':
			inField = true
			i++
			for i < len(s) && s[i] != '\'' {
				cur.WriteByte(s[i])
				i++
			}
			if i < len(s) {
				i++ // closing quote
			}
		default:
			inField = true
			if c == '\\' && i+1 < len(s) {
				cur.WriteByte(s[i+1])
				i += 2
				continue
			}
			cur.WriteByte(c)
			i++
		}
	}
	if inField || cur.Len() > 0 {
		fields = append(fields, cur.String())
	}
	return fields
}

// hasIncludeDir reports whether cgo flags name at least one include directory,
// in either the joined (-I/path) or separated (-I /path) spelling. Both match on
// the prefix, so the bare forms need no special case.
func hasIncludeDir(cgoFlags []string) bool {
	for _, f := range cgoFlags {
		if strings.HasPrefix(f, "-I") || strings.HasPrefix(f, "-isystem") {
			return true
		}
	}
	return false
}

// firstLine trims compiler output to its first non-empty line, so a probe
// failure reads as one actionable sentence instead of a clang banner.
func firstLine(out []byte) string {
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return "(no output)"
}
