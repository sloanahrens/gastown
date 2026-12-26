package townstate

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

// spillLedgerExport exports a town at rel through the spill path.
func spillLedgerExport(t *testing.T, rel, content string) ([]byte, ExportSummary) {
	t.Helper()
	var stream bytes.Buffer
	sum, err := Export(&stream, redactTown(t, rel, content), redactManifest(t), ExportOptions{Backup: true, JSONLScanBound: 16, SpillDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	return stream.Bytes(), sum
}

// TestExportBackupRedactsLedgerLineThroughSpill: a backed-up .jsonl ledger under
// .runtime/landings/ over JSONLScanBound is judged through the spill file with
// its token-shaped words blanked (after a space, after a \n escape and before
// one), so the line stays with the marker and nothing is omitted (gt-4v6d36).
func TestExportBackupRedactsLedgerLineThroughSpill(t *testing.T) {
	t.Parallel()
	prefix := shortestSecretPrefix(t)
	space := prefix + strings.Repeat("a", 24)
	after := prefix + strings.Repeat("b", 24)
	before := prefix + strings.Repeat("c", 24)
	const rel = ".runtime/landings/gastown.jsonl"
	line := `{"a":"use ` + space + `","b":"line\n` + after + `","c":"` + before + `\nline"}`
	stream, sum := spillLedgerExport(t, rel, line+"\n")

	want := `{"a":"use ` + redactedMarker + `","b":"line\n` + redactedMarker + `","c":"` + redactedMarker + `\nline"}` + "\n"
	got, ok := archiveFile(t, stream, rel)
	if !ok {
		t.Fatalf("the archive lacks %s, want the redacted ledger line", rel)
	}
	for i, planted := range []string{space, after, before} {
		if bytes.Contains(stream, []byte(planted)) {
			t.Errorf("the archive holds planted value %d", i)
		}
	}
	if got != want || !strings.Contains(got, redactedMarker) {
		t.Errorf("archived ledger differs from the redacted text (got %d bytes, want %d)", len(got), len(want))
	}
	if len(sum.Omitted) != 0 || len(sum.OmittedWhy) != 0 || sum.Skipped[SkipSecret] != 0 || sum.Files != 1 {
		t.Errorf("Omitted = %d, OmittedWhy = %d, SkipSecret = %d, Files = %d; want 0, 0, 0, 1",
			len(sum.Omitted), len(sum.OmittedWhy), sum.Skipped[SkipSecret], sum.Files)
	}
}

// TestExportBackupSpillDropsStillFlaggedLedgerLine: on the spill path, a ledger
// line under .runtime/landings/ that stays flagged after redaction (a value
// under a credential-named key) is left out with its marker and listed
// (gt-4v6d36).
func TestExportBackupSpillDropsStillFlaggedLedgerLine(t *testing.T) {
	t.Parallel()
	token := shortestSecretPrefix(t) + strings.Repeat("d", 24)
	const rel = ".runtime/landings/gastown.jsonl"
	clean := `{"theme":"dark"}` + "\n"
	bad := `{"api_key":"hunter2","note":"` + token + `"}` + "\n"
	stream, sum := spillLedgerExport(t, rel, clean+bad)

	if bytes.Contains(stream, []byte(token)) {
		t.Error("the archive holds the planted value")
	}
	want := clean + `{"backup_omitted_line":2,"rules":"json"}` + "\n"
	got, ok := archiveFile(t, stream, rel)
	if !ok {
		t.Fatalf("the archive lacks %s, want the ledger with the flagged line's marker", rel)
	}
	if got != want {
		t.Errorf("archived ledger differs from the marked text (got %d bytes, want %d)", len(got), len(want))
	}
	if !slices.Equal(sum.Omitted, []string{rel}) || sum.OmittedWhy[rel] != "json; 1 of 2 lines left out" {
		t.Errorf("Omitted = %v, OmittedWhy = %q; want %s with the still-flagged reason", sum.Omitted, sum.OmittedWhy[rel], rel)
	}
	if sum.Skipped[SkipSecret] != 0 || sum.Files != 1 {
		t.Errorf("SkipSecret = %d, Files = %d; want 0, 1", sum.Skipped[SkipSecret], sum.Files)
	}
}

// TestExportBackupSpillDropsFlaggedLineOutsideLandings: on the spill path, a
// flagged line of a .jsonl outside .runtime/landings/ is left out with its
// marker and listed as today (gt-4v6d36).
func TestExportBackupSpillDropsFlaggedLineOutsideLandings(t *testing.T) {
	t.Parallel()
	token := shortestSecretPrefix(t) + strings.Repeat("e", 24)
	const rel = "settings/gastown.jsonl"
	clean := `{"theme":"dark"}` + "\n"
	bad := `{"note":"` + token + `"}` + "\n"
	stream, sum := spillLedgerExport(t, rel, clean+bad)

	if bytes.Contains(stream, []byte(token)) {
		t.Error("the archive holds the planted value")
	}
	want := clean + `{"backup_omitted_line":2,"rules":"value:shape"}` + "\n"
	got, ok := archiveFile(t, stream, rel)
	if !ok {
		t.Fatalf("the archive lacks %s, want the ledger with the flagged line's marker", rel)
	}
	if got != want {
		t.Errorf("archived ledger differs from the marked text (got %d bytes, want %d)", len(got), len(want))
	}
	if !slices.Equal(sum.Omitted, []string{rel}) || sum.OmittedWhy[rel] != "value:shape; 1 of 2 lines left out" {
		t.Errorf("Omitted = %v, OmittedWhy = %q; want %s with the flagged line's reason", sum.Omitted, sum.OmittedWhy[rel], rel)
	}
	if sum.Skipped[SkipSecret] != 0 || sum.Files != 1 {
		t.Errorf("SkipSecret = %d, Files = %d; want 0, 1", sum.Skipped[SkipSecret], sum.Files)
	}
}
