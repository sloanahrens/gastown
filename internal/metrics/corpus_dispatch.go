package metrics

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// dispatchHeader is the dispatch table's columns, in order.
func dispatchHeader() []string {
	return []string{"bead", "rig", "polecat", "nudged_at", "gate_sling_at", "stop_began_at", "stopped_at", "elapsed_s", "checkpointed_at", "pushed_at"}
}

// buildDispatchTable is the header and one row per overrun-guard file that
// decodes, sorted by bead. A name not ending .json is not read; an unreadable
// directory or file is an error.
func buildDispatchTable(env Env) ([]string, []Row, error) {
	if env.ReadDir == nil || env.ReadFile == nil {
		return nil, nil, errors.New("dispatch table: Env.ReadDir or Env.ReadFile is unset")
	}
	dir := filepath.Join(env.Town, ".runtime", "overrun-guard")
	entries, err := env.ReadDir(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("list %s: %w", dir, err)
	}
	var beads []string
	for _, entry := range entries {
		if bead, ok := strings.CutSuffix(entry.Name, ".json"); ok {
			beads = append(beads, bead)
		}
	}
	slices.Sort(beads)
	rows := []Row{}
	for _, bead := range beads {
		path := filepath.Join(dir, bead+".json")
		data, err := env.ReadFile(path)
		if err != nil {
			return nil, nil, fmt.Errorf("read %s: %w", path, err)
		}
		if row, ok := dispatchRow(bead, data); ok {
			rows = append(rows, row)
		}
	}
	return dispatchHeader(), rows, nil
}

// overrunDispatch is the part of a guard state file a dispatch row reads; it
// has no branch field, so a branch name never reaches the corpus.
type overrunDispatch struct {
	Rig            string `json:"rig"`
	Polecat        string `json:"polecat"`
	NudgedAt       string `json:"nudged_at"`
	GateSlingAt    string `json:"gate_sling_at"`
	StopBeganAt    string `json:"stop_began_at"`
	StoppedAt      string `json:"stopped_at"`
	Elapsed        *int64 `json:"elapsed"`
	CheckpointedAt string `json:"checkpointed_at"`
	PushedAt       string `json:"pushed_at"`
}

// dispatchRow is one bead's guard state file as a table row. Data that is not
// an object, or has a value of the wrong type, returns false. Absent keys and
// the zero stamp are empty cells.
func dispatchRow(bead string, data []byte) (Row, bool) {
	var st *overrunDispatch
	if json.Unmarshal(data, &st) != nil || st == nil {
		return nil, false
	}
	elapsed := ""
	if st.Elapsed != nil {
		elapsed = strconv.FormatFloat(time.Duration(*st.Elapsed).Seconds(), 'f', -1, 64)
	}
	return Row{
		"bead":            bead,
		"rig":             st.Rig,
		"polecat":         st.Polecat,
		"nudged_at":       dispatchStamp(st.NudgedAt),
		"gate_sling_at":   dispatchStamp(st.GateSlingAt),
		"stop_began_at":   dispatchStamp(st.StopBeganAt),
		"stopped_at":      dispatchStamp(st.StoppedAt),
		"elapsed_s":       elapsed,
		"checkpointed_at": dispatchStamp(st.CheckpointedAt),
		"pushed_at":       dispatchStamp(st.PushedAt),
	}, true
}

// dispatchStamp is a stamp as written, or empty at the zero stamp.
func dispatchStamp(stamp string) string {
	if stamp == overrunZeroTime {
		return ""
	}
	return stamp
}
