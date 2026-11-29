package imagelog

import (
	"encoding/json"
	"time"
)

// Record is one images run as the ledger holds it: the run, the layers and
// times its log parsed to, and the parser's error text when the log was
// refused (gt-uv2d3h).
type Record struct {
	RunID      int64       `json:"run_id"`
	Commit     string      `json:"commit"`
	Status     string      `json:"status"`
	Started    time.Time   `json:"started"`
	Layers     []Image     `json:"layers"`
	Times      Times       `json:"times"`
	BuildTimes []BuildTime `json:"build_times"`
	Error      string      `json:"error,omitempty"` // the parser's error text; empty when the log parsed
}

// Line encodes r as one JSON object and a newline: the ledger holds one record
// per line, and its reader cuts the file by newline.
func (r Record) Line() []byte {
	// Record holds only numbers, strings, times and layer steps, so its JSON
	// cannot fail to encode.
	line, _ := json.Marshal(r)
	return append(line, '\n')
}
