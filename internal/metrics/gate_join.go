package metrics

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

// gateExplainOnly is the read-only list JoinGate declares.
var gateExplainOnly = []string{"gate_verdict", "gate_s"}

// parseGate splits gate_result's machine text into its verdict and step seconds.
func parseGate(text string) (verdict string, seconds float64, ok bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 || !slices.Contains([]string{"pass", "fail"}, strings.ToLower(fields[0])) {
		return "", 0, false
	}
	verdict = strings.ToLower(fields[0])
	open, close := strings.IndexByte(text, '('), strings.LastIndexByte(text, ')')
	if open < 0 || close < open {
		return "", 0, false
	}
	for _, entry := range strings.Split(text[open+1:close], ",") {
		fields := strings.Fields(entry)
		if len(fields) != 4 || fields[1] != "exit" {
			return "", 0, false
		}
		d, err := time.ParseDuration(fields[3])
		if err != nil {
			return "", 0, false
		}
		seconds += d.Seconds()
	}
	return verdict, seconds, true
}

// JoinGate appends gate_verdict and gate_s from gate_result's text, never the
// text itself; unparseable text leaves both cells empty and rows are copies.
func JoinGate(header []string, rows []Row) ([]string, []Row) {
	header = slices.Clone(header)
	for _, column := range gateExplainOnly {
		if !slices.Contains(header, column) {
			header = append(header, column)
		}
	}
	joined := make([]Row, len(rows))
	for i, row := range rows {
		out := make(Row, len(row)+len(gateExplainOnly))
		for name, value := range row {
			out[name] = value
		}
		out["gate_verdict"], out["gate_s"] = "", ""
		if verdict, seconds, ok := parseGate(row["gate_result"]); ok {
			out["gate_verdict"], out["gate_s"] = verdict, strconv.FormatFloat(seconds, 'f', 0, 64)
		}
		joined[i] = out
	}
	return header, joined
}
