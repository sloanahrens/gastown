package metrics

import (
	"encoding/json"
	"strconv"
)

// usageHeader is the usage table's columns, in the order usageRow fills them.
func usageHeader() []string {
	return []string{"bead", "rig", "class", "seat", "start", "end", "wall_s", "model", "calls", "input_tokens", "output_tokens", "cache_read_tokens", "cache_creation_tokens", "est_cost_usd", "edits", "test_runs", "failed_test_runs", "tool_calls", "sessions"}
}

// usageWork is a work record as the usage table reads it. Only these keys reach
// a cell. Rig, class and seat pass plainCell and start and end pass timeCell, so
// a sentence in any of them is an empty cell; an absent number is nil.
type usageWork struct {
	Rig      string                 `json:"rig"`
	Class    string                 `json:"class"`
	Seat     string                 `json:"seat"`
	Start    string                 `json:"start"`
	End      string                 `json:"end"`
	WallS    *float64               `json:"wall_s"`
	Models   map[string]usageCounts `json:"models"`
	EstCost  *float64               `json:"est_cost_usd"`
	Activity struct {
		Edits          *int `json:"edits"`
		TestRuns       *int `json:"test_runs"`
		FailedTestRuns *int `json:"failed_test_runs"`
		ToolCalls      *int `json:"tool_calls"`
	} `json:"activity"`
	Sessions []json.RawMessage `json:"sessions"`
}

// usageCounts is one model's calls and tokens in a work record.
type usageCounts struct {
	Calls         *int `json:"calls"`
	Input         *int `json:"input"`
	Output        *int `json:"output"`
	CacheRead     *int `json:"cache_read"`
	CacheCreation *int `json:"cache_creation"`
}

// usageRow is one work record as a usage table row, or false when the bead is not
// a plain id or the data does not decode to a record. model is the model with the
// most calls, as dominantModel picks it; the call and token cells sum over the models.
func usageRow(bead string, data []byte) (Row, bool) {
	id := plainCell(bead)
	if id == "" {
		return nil, false
	}
	var w *usageWork
	if json.Unmarshal(data, &w) != nil || w == nil {
		return nil, false
	}
	var calls, input, output, cacheRead, cacheCreation *int
	models := make(map[string]UsageModel, len(w.Models))
	for name, m := range w.Models {
		n := 0
		if m.Calls != nil {
			n = *m.Calls
		}
		models[name] = UsageModel{Calls: n}
		calls, input = add(calls, m.Calls), add(input, m.Input)
		output, cacheRead = add(output, m.Output), add(cacheRead, m.CacheRead)
		cacheCreation = add(cacheCreation, m.CacheCreation)
	}
	sessions := ""
	if w.Sessions != nil {
		sessions = strconv.Itoa(len(w.Sessions))
	}
	return Row{"bead": id, "rig": plainCell(w.Rig), "class": plainCell(w.Class), "seat": plainCell(w.Seat),
		"start": timeCell(w.Start), "end": timeCell(w.End),
		"wall_s": numCell(w.WallS), "model": plainCell(dominantModel(models)), "calls": numCell(calls),
		"input_tokens": numCell(input), "output_tokens": numCell(output), "cache_read_tokens": numCell(cacheRead),
		"cache_creation_tokens": numCell(cacheCreation), "est_cost_usd": numCell(w.EstCost),
		"edits": numCell(w.Activity.Edits), "test_runs": numCell(w.Activity.TestRuns),
		"failed_test_runs": numCell(w.Activity.FailedTestRuns), "tool_calls": numCell(w.Activity.ToolCalls),
		"sessions": sessions}, true
}

// add is total with one more count; a total that no model carries stays nil.
func add(total, v *int) *int {
	if v == nil {
		return total
	}
	if total == nil {
		total = new(int)
	}
	*total += *v
	return total
}

// numCell is an optional number as a cell; nil, an absent key, is empty.
func numCell[T int | float64](v *T) string {
	if v == nil {
		return ""
	}
	return strconv.FormatFloat(float64(*v), 'f', -1, 64)
}
