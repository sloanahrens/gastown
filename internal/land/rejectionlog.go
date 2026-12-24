package land

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
)

// RejectionRecord is one landing rejection in the town's ledger.
type RejectionRecord struct {
	BeadID string    `json:"bead"`
	Rig    string    `json:"rig"`
	Kind   string    `json:"kind"`
	Agent  string    `json:"agent"`
	Branch string    `json:"branch"`
	Head   string    `json:"head"`
	At     time.Time `json:"at"`
}

// RejectionsFile is the town's append-only rejection ledger.
type RejectionsFile struct{ Path string }

// rejectionsMu serializes this process's writes to the rejection ledger.
var rejectionsMu sync.Mutex

// TownRejectionsFile is <town>/.runtime/landings/rejections/rejections.jsonl.
// It sits in a subdirectory of the landings directory: the landing readers
// skip directories, and the manifest entry for landings backs it up and rolls it back.
func TownRejectionsFile(townRoot string) *RejectionsFile {
	return &RejectionsFile{Path: filepath.Join(constants.TownRuntimePath(townRoot), "landings", "rejections", "rejections.jsonl")}
}

// Append writes rec as one line with appendJSONLine's guarantees.
func (f *RejectionsFile) Append(rec RejectionRecord) error {
	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("encoding rejection record: %w", err)
	}
	rejectionsMu.Lock()
	defer rejectionsMu.Unlock()
	return appendJSONLine(f.Path, append(line, '\n'), nil)
}
