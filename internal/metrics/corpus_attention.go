package metrics

import (
	"encoding/json"
	"strconv"
)

// attentionHeader is the attention table's columns; text and key are not among them.
func attentionHeader() []string {
	return []string{"ts", "class", "severity", "state", "rule", "handled", "wake"}
}

// attentionRow decodes one events.jsonl line into one row; an absent column is empty.
// A string ts goes through timeCell and a string class, severity, state or rule through plainCell.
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
			case "class", "severity", "state", "rule":
				row[col] = plainCell(x)
			default:
				row[col] = x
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
