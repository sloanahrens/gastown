package metrics

import (
	"regexp"
	"time"
)

// plainCell returns s when it is a 1 to 80 character id or enum, and "" otherwise.
func plainCell(s string) string {
	if regexp.MustCompile(`^[A-Za-z0-9._:/@+-]{1,80}$`).MatchString(s) {
		return s
	}
	return ""
}

// timeCell returns s when it parses as an RFC 3339 timestamp, and "" otherwise.
func timeCell(s string) string {
	if _, err := time.Parse(time.RFC3339, s); err != nil {
		return ""
	}
	return s
}
