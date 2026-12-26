package attention

import (
	"fmt"
	"strings"
	"time"
)

// backupUploadStaleAfter is the age past which a kind's last good upload
// raises the item (gt-58arok).
const backupUploadStaleAfter = 36 * time.Hour

// BackupUploadItems returns one medium host-backup-upload item for a failed
// upload, carrying failure. Otherwise it returns one item naming each of
// forgejo-dump, forgejo-repos, dolt, tracker, forgejo-packages and ledger that
// has no good upload or whose last good upload is over 36 hours before now
// (gt-58arok, gt-cufom4, gt-rbwcu3).
func BackupUploadItems(failure string, lastGood map[string]time.Time, now time.Time) []Item {
	if failure != "" {
		return []Item{backupUploadItem(fmt.Sprintf(
			"backup upload failed: %s; the newest upload may be incomplete", failure))}
	}
	var late []string
	for _, kind := range []string{"forgejo-dump", "forgejo-repos", "dolt", "tracker", "forgejo-packages", "ledger"} {
		t, ok := lastGood[kind]
		switch age := now.Sub(t); {
		case !ok || t.IsZero():
			late = append(late, kind+" has no good upload")
		case age > backupUploadStaleAfter:
			late = append(late, fmt.Sprintf("%s last good upload is %s old", kind, age.Truncate(time.Minute)))
		}
	}
	if len(late) == 0 {
		return nil
	}
	return []Item{backupUploadItem("backup upload is behind: " + strings.Join(late, "; "))}
}

// backupUploadItem is the one item every backup upload condition raises, keyed
// by its rule (gt-58arok).
func backupUploadItem(summary string) Item {
	return Item{
		Key:      RuleHostBackupUpload,
		Kind:     KindHostBackupUpload,
		Severity: SeverityMedium,
		Summary:  summary,
	}
}
