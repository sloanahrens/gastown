package attention

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// TestHostBackupUploadTables pins the judge's kind, rule, flags and owner (gt-58arok).
func TestHostBackupUploadTables(t *testing.T) {
	t.Parallel()

	if !slices.Contains(Kinds(), KindHostBackupUpload) {
		t.Errorf("Kinds() does not list %q", KindHostBackupUpload)
	}
	if got := RuleFor(Item{Kind: KindHostBackupUpload}); got != RuleHostBackupUpload {
		t.Errorf("RuleFor(%q) = %q, want %q", KindHostBackupUpload, got, RuleHostBackupUpload)
	}
	if f, ok := Flags(RuleHostBackupUpload); !ok || f != flagsAsk {
		t.Errorf("Flags(%q) = %+v (found %v), want flagsAsk", RuleHostBackupUpload, f, ok)
	}
	if got := RuleOwner(RuleHostBackupUpload); got != OwnerOverseer {
		t.Errorf("RuleOwner(%q) = %q, want %q", RuleHostBackupUpload, got, OwnerOverseer)
	}
}

// TestBackupUploadItems is the freshness arithmetic over every backup kind (gt-58arok).
func TestBackupUploadItems(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	fresh := func(edit func(map[string]time.Time)) map[string]time.Time {
		m := map[string]time.Time{"forgejo-dump": now.Add(-time.Hour), "forgejo-repos": now.Add(-time.Hour), "dolt": now.Add(-time.Hour), "tracker": now.Add(-time.Hour), "forgejo-packages": now.Add(-time.Hour), "ledger": now.Add(-time.Hour)}
		edit(m)
		return m
	}
	noEdit := func(map[string]time.Time) {}
	for _, tc := range []struct {
		name     string
		failure  string
		lastGood map[string]time.Time
		carries  string
		misses   string
		raises   bool
	}{
		{"fresh", "", fresh(noEdit), "", "", false},
		{"stale", "", fresh(func(m map[string]time.Time) { m["forgejo-dump"] = now.Add(-36*time.Hour - time.Minute) }), "forgejo-dump last good upload is 36h1m0s old", "forgejo-repos", true},
		{"missing kind", "", fresh(func(m map[string]time.Time) { delete(m, "dolt") }), "dolt has no good upload", "forgejo-dump", true},
		{"zero time", "", fresh(func(m map[string]time.Time) { m["forgejo-repos"] = time.Time{} }), "forgejo-repos has no good upload", "dolt", true},
		{"stale tracker", "", fresh(func(m map[string]time.Time) { m["tracker"] = now.Add(-36*time.Hour - time.Minute) }), "tracker last good upload is 36h1m0s old", "forgejo-dump", true},
		{"missing tracker", "", fresh(func(m map[string]time.Time) { delete(m, "tracker") }), "tracker has no good upload", "forgejo-dump", true},
		{"missing forgejo-packages", "", fresh(func(m map[string]time.Time) { delete(m, "forgejo-packages") }), "forgejo-packages has no good upload", "forgejo-dump", true},
		{"stale forgejo-packages", "", fresh(func(m map[string]time.Time) { m["forgejo-packages"] = now.Add(-36*time.Hour - time.Minute) }), "forgejo-packages last good upload is 36h1m0s old", "forgejo-dump", true},
		{"missing ledger", "", fresh(func(m map[string]time.Time) { delete(m, "ledger") }), "ledger has no good upload", "forgejo-dump", true},
		{"stale ledger", "", fresh(func(m map[string]time.Time) { m["ledger"] = now.Add(-36*time.Hour - time.Minute) }), "ledger last good upload is 36h1m0s old", "forgejo-dump", true},
		{"failure", "upload aborted", fresh(noEdit), "upload aborted", "dolt", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			items := BackupUploadItems(tc.failure, tc.lastGood, now)
			if !tc.raises {
				if len(items) != 0 {
					t.Fatalf("items = %+v, want none", items)
				}
				return
			}
			if len(items) != 1 || items[0].Key != RuleHostBackupUpload || items[0].Kind != KindHostBackupUpload || items[0].Severity != SeverityMedium {
				t.Fatalf("items = %+v, want one medium %q item keyed %q", items, KindHostBackupUpload, RuleHostBackupUpload)
			}
			if s := items[0].Summary; !strings.Contains(s, tc.carries) || (tc.misses != "" && strings.Contains(s, tc.misses)) {
				t.Errorf("Summary = %q, want it to carry %q and not %q", s, tc.carries, tc.misses)
			}
		})
	}
}
