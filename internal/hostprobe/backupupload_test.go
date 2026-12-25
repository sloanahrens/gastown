package hostprobe

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestBackupUpload: a reading carries the kind times, a file without the
// key reads nil, and a non-object value, an unknown kind or a bad time is refused.
func TestBackupUpload(t *testing.T) {
	t.Parallel()
	now := testAt()
	for _, tc := range []struct {
		name, fields, wantErr string
		want                  *BackupUpload
	}{
		{"present", `"backup_upload":{"value":{"forgejo-dump":"2026-11-27T03:15:00Z","forgejo-repos":"2026-11-27T03:20:00Z","dolt":"2026-11-27T03:30:00Z","ledger":"2026-11-27T03:40:00Z","tracker":"2026-11-27T03:50:00Z","forgejo-packages":"2026-11-27T04:00:00Z"},"err":""}`, "", &BackupUpload{
			ForgejoDump:     time.Date(2026, 11, 27, 3, 15, 0, 0, time.UTC),
			ForgejoRepos:    time.Date(2026, 11, 27, 3, 20, 0, 0, time.UTC),
			Dolt:            time.Date(2026, 11, 27, 3, 30, 0, 0, time.UTC),
			Ledger:          time.Date(2026, 11, 27, 3, 40, 0, 0, time.UTC),
			Tracker:         time.Date(2026, 11, 27, 3, 50, 0, 0, time.UTC),
			ForgejoPackages: time.Date(2026, 11, 27, 4, 0, 0, 0, time.UTC),
		}},
		{"ledger alone", `"backup_upload":{"value":{"ledger":"2026-11-27T03:40:00Z"},"err":""}`, "", &BackupUpload{
			Ledger: time.Date(2026, 11, 27, 3, 40, 0, 0, time.UTC),
		}},
		{"town-state alone", `"backup_upload":{"value":{"town-state":"2026-11-27T04:10:00Z"},"err":""}`, "", &BackupUpload{
			TownState: time.Date(2026, 11, 27, 4, 10, 0, 0, time.UTC),
		}},
		{"absent", `"mem_free_pct":{"value":94}`, "", nil},
		{"a value that is not an object", `"backup_upload":{"value":"oops","err":""}`, "value does not decode", nil},
		{"a bad time", `"backup_upload":{"value":{"dolt":"yesterday"},"err":""}`, `backup upload kind "dolt"`, nil},
		{"a bad town-state time", `"backup_upload":{"value":{"town-state":"yesterday"},"err":""}`, `backup upload kind "town-state"`, nil},
		{"an unknown kind", `"backup_upload":{"value":{"forgejo-restic":"2026-11-27T03:15:00Z"},"err":""}`, "unknown backup upload kind", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeProbes(t, fmt.Sprintf(`{"v":%d,"at":%q,%s}`, SchemaVersion, now.Format(time.RFC3339), tc.fields))
			got, err := Read(path, now, 3*time.Minute)
			if err != nil {
				t.Fatalf("Read refused the file over one field's reading: %v", err)
			}
			if tc.want == nil && tc.wantErr == "" {
				if got.BackupUpload != nil {
					t.Errorf("BackupUpload = %+v, want nil for a file without the key", *got.BackupUpload)
				}
				return
			}
			if got.BackupUpload == nil {
				t.Fatalf("BackupUpload = nil, want the reading the file carries")
			}
			if tc.wantErr != "" {
				if got.BackupUpload.Value != (BackupUpload{}) || !strings.Contains(got.BackupUpload.Err, tc.wantErr) {
					t.Errorf("BackupUpload = %+v, want a refusal stating %q", *got.BackupUpload, tc.wantErr)
				}
				return
			}
			if got.BackupUpload.Err != "" {
				t.Errorf("BackupUpload.Err = %q, want the reading to decode", got.BackupUpload.Err)
			}
			v := got.BackupUpload.Value
			if !v.ForgejoDump.Equal(tc.want.ForgejoDump) || !v.ForgejoRepos.Equal(tc.want.ForgejoRepos) || !v.Dolt.Equal(tc.want.Dolt) || !v.Ledger.Equal(tc.want.Ledger) || !v.Tracker.Equal(tc.want.Tracker) || !v.ForgejoPackages.Equal(tc.want.ForgejoPackages) || !v.TownState.Equal(tc.want.TownState) {
				t.Errorf("BackupUpload.Value = %+v, want %+v", v, *tc.want)
			}
		})
	}
}
