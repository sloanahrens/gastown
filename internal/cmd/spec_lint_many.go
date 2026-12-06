package cmd

import "strings"

// lintEachBead runs one for every distinct id in order, never stopping at a
// refusal, and answers the worst code (0 clean, 1 refused, 2 needs planning).
// No ids answers 1; a blank id is refused without calling one; a repeat runs once.
func lintEachBead(ids []string, one func(id string) int) int {
	code := -1
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if strings.TrimSpace(id) == "" {
			code = max(code, specLintExitRefused)
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		code = max(code, one(id))
	}
	if code < 0 {
		return specLintExitRefused
	}
	return code
}
