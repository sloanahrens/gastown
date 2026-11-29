package daemon

import (
	"fmt"
	"strconv"
	"strings"
)

type cacheTrimStatsField struct{ line, ledger string }

// cacheTrimPlanStatsFields are the plan line's fields, in the order trim-list-write prints them.
var cacheTrimPlanStatsFields = []cacheTrimStatsField{{"files", "claim_files"}, {"total_bytes", "claim_bytes_before"}, {"planned_bytes", "planned_bytes"}, {"protected_bytes", "protected_bytes"}, {"young_bytes", "young_bytes"}, {"over_bytes", "over_bytes"}, {"headers", "headers_read"}, {"walk_ms", "walk_ms"}, {"header_ms", "header_ms"}}

// cacheTrimRemovalStatsFields are the removal line's fields, in the order trim-paths prints them.
var cacheTrimRemovalStatsFields = []cacheTrimStatsField{{"removed_bytes", "removed_bytes"}, {"elapsed_ms", "removal_ms"}}

func cacheTrimPlanStats(log string) (map[string]int64, error) {
	return cacheTrimHelperStats(log, "plan", cacheTrimPlanStatsFields)
}

func cacheTrimRemovalStats(log string) (map[string]int64, error) {
	return cacheTrimHelperStats(log, "removal", cacheTrimRemovalStatsFields)
}

// cacheTrimHelperStats returns the fields of log's one line whose first word is
// kind under their ledger keys. It refuses, with a nil map, any other count of
// such lines, a cut final line, and a field missing, repeated, unknown or not a
// non-negative int64 in decimal digits. The error quotes the matched line's
// first 80 runes and nothing else from the log: a reason names only a field
// from the parser's own table, never a raw field or value.
func cacheTrimHelperStats(log, kind string, fields []cacheTrimStatsField) (map[string]int64, error) {
	lines := strings.Split(log, "\n")
	var found []string
	for i, line := range lines {
		if f := strings.Fields(line); len(f) > 0 && f[0] == kind {
			if i == len(lines)-1 && !strings.HasSuffix(log, "\n") {
				return nil, cacheTrimStatsRefuse(kind, line, "has no final newline: a cut log")
			}
			found = append(found, line)
		}
	}
	if len(found) != 1 {
		return nil, fmt.Errorf("the log holds %d %s lines; want one", len(found), kind)
	}
	byName := make(map[string]cacheTrimStatsField, len(fields))
	for _, f := range fields {
		byName[f.line] = f
	}
	got := make(map[string]int64, len(fields))
	for _, raw := range strings.Fields(found[0])[1:] {
		name, value, ok := strings.Cut(raw, "=")
		f, known := byName[name]
		if !ok || !known {
			return nil, cacheTrimStatsRefuse(kind, found[0], "has an unknown or malformed field")
		}
		if _, dup := got[f.ledger]; dup {
			return nil, cacheTrimStatsRefuse(kind, found[0], fmt.Sprintf("repeats the field %q", f.line))
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if !allDigits(value) || err != nil {
			return nil, cacheTrimStatsRefuse(kind, found[0], fmt.Sprintf("has field %q that is not a non-negative int64", f.line))
		}
		got[f.ledger] = n
	}
	for _, f := range fields {
		if _, ok := got[f.ledger]; !ok {
			return nil, cacheTrimStatsRefuse(kind, found[0], fmt.Sprintf("is missing the field %q", f.line))
		}
	}
	return got, nil
}

// cacheTrimStatsRefuse names kind, the first 80 runes of line, and why.
func cacheTrimStatsRefuse(kind, line, why string) error {
	if r := []rune(line); len(r) > 80 {
		line = string(r[:80])
	}
	return fmt.Errorf("the %s line %q %s", kind, line, why)
}
