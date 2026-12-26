package townstate

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

// redactManifest walks .runtime/landings and settings, a row outside it.
func redactManifest(t *testing.T) *Manifest {
	t.Helper()
	m := &Manifest{Entries: []Entry{
		{Path: ".runtime/landings", Owner: OwnerDaemon, Backup: true, Why: "test: the verdict files under the landings row"},
		{Path: "settings", Owner: OwnerDaemon, Backup: true, Why: "test: a flagged file outside the landings row"},
	}}
	if err := m.Validate(); err != nil {
		t.Fatalf("the test manifest: %v", err)
	}
	return m
}

// redactTown is a temporary town holding one file at rel with content.
func redactTown(t *testing.T, rel, content string) string {
	t.Helper()
	town := t.TempDir()
	writeRegistry(t, town)
	writeStateFile(t, town, rel, content, 0o644)
	return town
}

// TestExportBackupRedactsVerdictFileInPlace: a flagged verdict file under
// .runtime/landings/ is archived with its values blanked, not omitted (gt-5s1t7v).
func TestExportBackupRedactsVerdictFileInPlace(t *testing.T) {
	t.Parallel()
	prefix := shortestSecretPrefix(t)
	space := prefix + strings.Repeat("a", 24)
	after := prefix + strings.Repeat("b", 24)
	before := prefix + strings.Repeat("c", 24)
	const rel = ".runtime/landings/verdicts/gastown/gt-a/abcdef012345.json"
	town := redactTown(t, rel,
		`{"a":"use `+space+`","b":"line\n`+after+`","c":"`+before+`\nline"}`)

	var stream bytes.Buffer
	sum, err := Export(&stream, town, redactManifest(t), ExportOptions{Backup: true})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	want := `{"a":"use ` + redactedMarker + `","b":"line\n` + redactedMarker + `","c":"` + redactedMarker + `\nline"}`
	got, ok := archiveFile(t, stream.Bytes(), rel)
	if !ok {
		t.Fatalf("the archive lacks %s, want the redacted verdict file", rel)
	}
	for i, planted := range []string{space, after, before} {
		if bytes.Contains(stream.Bytes(), []byte(planted)) {
			t.Errorf("the archive holds planted value %d", i)
		}
	}
	if got != want || !strings.Contains(got, redactedMarker) {
		t.Errorf("archived verdict differs from the redacted text (got %d bytes, want %d)", len(got), len(want))
	}
	if len(sum.Omitted) != 0 || sum.Skipped[SkipSecret] != 0 || sum.Files != 1 {
		t.Errorf("Omitted = %d, SkipSecret = %d, Files = %d; want 0, 0, 1", len(sum.Omitted), sum.Skipped[SkipSecret], sum.Files)
	}
}

// TestExportBackupOmitsWholeWhenRedactionCannotSaveIt: a still-flagged verdict
// and a file outside the redaction scope stay omitted or filtered as before.
func TestExportBackupOmitsWholeWhenRedactionCannotSaveIt(t *testing.T) {
	t.Parallel()
	token := shortestSecretPrefix(t) + strings.Repeat("d", 24)
	for _, f := range []struct {
		name, rel, content, why string
		kept                    bool
	}{
		{"stays flagged", ".runtime/landings/verdicts/gastown/gt-a/abc.json", `{"api_key":"hunter2","note":"` + token + `"}`, "json", false},
		{"outside landings", "settings/verdicts/gastown/gt-a/abc.json", `{"note":"` + token + `"}`, "value:shape", false},
		{"outside landings jsonl", "settings/gastown.jsonl", "{\"theme\":\"dark\"}\n{\"note\":\"" + token + "\"}\n", "value:shape; 1 of 2 lines left out", true},
		{"gzip verdict", ".runtime/landings/verdicts/gastown/gt-a/packed.json.gz", string(gzipBytes(t, []byte(`{"note":"`+token+`"}`))), "value:shape", false},
	} {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			town := redactTown(t, f.rel, f.content)
			var stream bytes.Buffer
			sum, err := Export(&stream, town, redactManifest(t), ExportOptions{Backup: true})
			if err != nil {
				t.Fatalf("Export: %v", err)
			}
			if bytes.Contains(stream.Bytes(), []byte(token)) {
				t.Error("the archive holds the planted value")
			}
			_, present := archiveFile(t, stream.Bytes(), f.rel)
			if present != f.kept {
				t.Errorf("archived %s present = %v, want %v", f.rel, present, f.kept)
			}
			if !slices.Equal(sum.Omitted, []string{f.rel}) || sum.OmittedWhy[f.rel] != f.why {
				t.Errorf("Omitted = %v, OmittedWhy = %q; want %s with %q", sum.Omitted, sum.OmittedWhy[f.rel], f.rel, f.why)
			}
			skip := sum.Skipped[SkipSecret]
			if (skip == 0) != f.kept {
				t.Errorf("SkipSecret = %d, kept = %v; want a kept file uncounted", skip, f.kept)
			}
		})
	}
}

// TestExportBackupRedactsLedgerLineInPlace: a flagged .jsonl review ledger under
// .runtime/landings/ is archived with the token-shaped words on its line blanked
// (after a space, after a \n escape and before one), not omitted or filtered
// (gt-iak970).
func TestExportBackupRedactsLedgerLineInPlace(t *testing.T) {
	t.Parallel()
	prefix := shortestSecretPrefix(t)
	space := prefix + strings.Repeat("a", 24)
	after := prefix + strings.Repeat("b", 24)
	before := prefix + strings.Repeat("c", 24)
	const rel = ".runtime/landings/gastown.jsonl"
	line := `{"a":"use ` + space + `","b":"line\n` + after + `","c":"` + before + `\nline"}`
	town := redactTown(t, rel, line+"\n")

	var stream bytes.Buffer
	sum, err := Export(&stream, town, redactManifest(t), ExportOptions{Backup: true})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	want := `{"a":"use ` + redactedMarker + `","b":"line\n` + redactedMarker + `","c":"` + redactedMarker + `\nline"}` + "\n"
	got, ok := archiveFile(t, stream.Bytes(), rel)
	if !ok {
		t.Fatalf("the archive lacks %s, want the redacted ledger line", rel)
	}
	for i, planted := range []string{space, after, before} {
		if bytes.Contains(stream.Bytes(), []byte(planted)) {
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

// TestExportBackupDropsStillFlaggedLedgerLine: a review ledger line under
// .runtime/landings/ that stays flagged after redaction (a value under a
// credential-named key) is left out with its marker line and the ledger is
// listed; its token-shaped word never reaches the archive (gt-iak970).
func TestExportBackupDropsStillFlaggedLedgerLine(t *testing.T) {
	t.Parallel()
	token := shortestSecretPrefix(t) + strings.Repeat("e", 24)
	const rel = ".runtime/landings/gastown.jsonl"
	clean := `{"theme":"dark"}` + "\n"
	bad := `{"api_key":"hunter2","note":"` + token + `"}` + "\n"
	town := redactTown(t, rel, clean+bad)

	var stream bytes.Buffer
	sum, err := Export(&stream, town, redactManifest(t), ExportOptions{Backup: true})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if bytes.Contains(stream.Bytes(), []byte(token)) {
		t.Error("the archive holds the planted value")
	}
	want := clean + `{"backup_omitted_line":2,"rules":"json"}` + "\n"
	got, ok := archiveFile(t, stream.Bytes(), rel)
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
