package imagelog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// earlierRecords reads every record the ledger holds, live file first. A file
// that does not exist holds nothing; a file that cannot be read, and a line
// that does not decode, are errors: a run is never sized against a history the
// collector could not read whole, since a torn line could hide an earlier
// record of the image.
func earlierRecords(l *Ledger) (earlierImages, error) {
	var recs earlierImages
	for _, path := range []string{l.path, l.path + ".1"} {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("imagelog: read %s: %w", path, err)
		}
		for i, line := range bytes.Split(data, []byte("\n")) {
			if len(line) == 0 {
				continue
			}
			var rec Record
			// A record the encoder wrote always names its run; a line without
			// one is torn.
			if err := json.Unmarshal(line, &rec); err != nil || rec.RunID == 0 {
				return nil, fmt.Errorf("imagelog: read %s: line %d holds no record, so an earlier image's layers are unknown", path, i+1)
			}
			recs = append(recs, rec)
		}
	}
	return recs, nil
}
