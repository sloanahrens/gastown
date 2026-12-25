package hostprobe

import (
	"encoding/json"
	"fmt"
	"time"
)

// BackupUpload is when this host last uploaded each kind of backup (forgejo-dump,
// forgejo-repos, dolt, ledger, tracker, forgejo-packages and town-state),
// published in the backup_upload field; a kind with no key reads as the zero time.
type BackupUpload struct {
	ForgejoDump     time.Time `json:"forgejo-dump"`
	ForgejoRepos    time.Time `json:"forgejo-repos"`
	Dolt            time.Time `json:"dolt"`
	Ledger          time.Time `json:"ledger"`
	Tracker         time.Time `json:"tracker"`
	ForgejoPackages time.Time `json:"forgejo-packages"`
	TownState       time.Time `json:"town-state"`
}

// UnmarshalJSON refuses a kind this type does not know and a time that is not
// RFC 3339, so a renamed kind or a broken stamp is not read as a kind that never
// uploaded; Field keeps either refusal in this field's Err.
func (b *BackupUpload) UnmarshalJSON(data []byte) error {
	var kinds map[string]json.RawMessage
	if err := json.Unmarshal(data, &kinds); err != nil {
		return err
	}
	var upload BackupUpload
	for kind, raw := range kinds {
		var at *time.Time
		switch kind {
		case "forgejo-dump":
			at = &upload.ForgejoDump
		case "forgejo-repos":
			at = &upload.ForgejoRepos
		case "dolt":
			at = &upload.Dolt
		case "ledger":
			at = &upload.Ledger
		case "tracker":
			at = &upload.Tracker
		case "forgejo-packages":
			at = &upload.ForgejoPackages
		case "town-state":
			at = &upload.TownState
		default:
			return fmt.Errorf("unknown backup upload kind %q", kind)
		}
		if err := json.Unmarshal(raw, at); err != nil {
			return fmt.Errorf("backup upload kind %q: %w", kind, err)
		}
	}
	*b = upload
	return nil
}
