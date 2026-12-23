package metrics

import "time"

// plainCell returns s when it is a 1 to 80 byte id or enum, and "" otherwise.
// A multibyte rune has no byte in the set, so it is refused.
func plainCell(s string) string {
	if len(s) < 1 || len(s) > 80 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case c == '.', c == '_', c == ':', c == '/', c == '@', c == '+', c == '-':
		default:
			return ""
		}
	}
	return s
}

// timeCell returns s when it parses as an RFC 3339 timestamp, and "" otherwise.
func timeCell(s string) string {
	if _, err := time.Parse(time.RFC3339, s); err != nil {
		return ""
	}
	return s
}
