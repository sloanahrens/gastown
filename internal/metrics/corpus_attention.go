package metrics

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

// attentionHeader is the attention table's columns; text and key are not among them.
func attentionHeader() []string {
	return []string{"ts", "class", "severity", "state", "rule", "handled", "wake"}
}

// attentionRow decodes one events.jsonl line into one row; an absent column is empty.
// A string ts goes through timeCell and every other string column, handled and wake included, through plainCell.
// A line that is not one JSON object, or a column that is null, an object or an array, is refused.
func attentionRow(line string) (Row, bool) {
	var event map[string]any
	if err := json.Unmarshal([]byte(line), &event); err != nil || event == nil {
		return nil, false
	}
	row := Row{}
	for _, col := range attentionHeader() {
		v, present := event[col]
		switch x := v.(type) {
		case string:
			switch col {
			case "ts":
				row[col] = timeCell(x)
			default:
				row[col] = plainCell(x)
			}
		case bool:
			row[col] = strconv.FormatBool(x)
		case float64:
			row[col] = strconv.FormatFloat(x, 'f', -1, 64)
		case nil:
			if present {
				return nil, false
			}
			row[col] = ""
		default:
			return nil, false
		}
	}
	return row, true
}

// publishCorpusAttention publishes the events as attention-events.csv; a line attentionRow refuses is skipped.
func publishCorpusAttention(env Env, dir string) error {
	return publishCorpusBuilt(dir, "attention-events.csv", func() ([]string, []Row, error) {
		path := filepath.Join(env.Town, ".runtime", "attention", "events.jsonl")
		data, err := env.ReadFile(path)
		if err != nil {
			return nil, nil, fmt.Errorf("attention %s: %w", path, err)
		}
		var rows []Row
		for _, line := range strings.Split(string(data), "\n") {
			if row, ok := attentionRow(line); ok {
				rows = append(rows, row)
			}
		}
		return attentionHeader(), rows, nil
	})
}
