package imagelog

import (
	"encoding/json"
	"time"
)

// Record is one images run as the ledger holds it: the run, the layers and
// times its log parsed to, the figures of the images a successful run pushed,
// and the parser's error text when the log was refused (gt-uv2d3h, gt-m12l2b).
type Record struct {
	RunID      int64         `json:"run_id"`
	Commit     string        `json:"commit"`
	Status     string        `json:"status"`
	Started    time.Time     `json:"started"`
	Layers     []Image       `json:"layers"`
	Times      Times         `json:"times"`
	BuildTimes []BuildTime   `json:"build_times"`
	Images     []PushedImage `json:"images,omitempty"` // the images a successful run pushed, sized from the registry
	Error      string        `json:"error,omitempty"`  // the parser's error text; empty when the log parsed
}

// PushedImage is one image a run pushed: its repository name, the compressed
// bytes of its layers, the bytes of layers the newest earlier record of the
// same image did not have, and the layer digests both figures came from. An
// image whose manifest the registry refused keeps no figures and no digests,
// and its error in Error instead.
type PushedImage struct {
	Name     string   `json:"name"`
	Size     *int64   `json:"size,omitempty"`
	NewBytes *int64   `json:"new_bytes,omitempty"`
	Layers   []string `json:"layers,omitempty"`
	Error    string   `json:"error,omitempty"`
}

// Line encodes r as one JSON object and a newline: the ledger holds one record
// per line, and its reader cuts the file by newline.
func (r Record) Line() []byte {
	// Record holds only numbers, strings, times and slices of them, so its JSON
	// cannot fail to encode.
	line, _ := json.Marshal(r)
	return append(line, '\n')
}
