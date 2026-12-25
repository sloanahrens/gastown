package townstate

import (
	"bytes"
	"slices"
	"testing"
)

// TestExportBackupOmitsAJSONWhoseOnlyTokenIsAKey: a .json file whose only token-shaped
// text is an object key is omitted whole and listed with the fixed rule value:shape. The
// token never reaches the archive, and the reason holds none of the key.
func TestExportBackupOmitsAJSONWhoseOnlyTokenIsAKey(t *testing.T) {
	t.Parallel()
	const rel = "settings/config.json"
	town := ledgerTown(t, rel, `{"`+omittedToken+`":"x"}`+"\n")

	var backup bytes.Buffer
	sum, err := Export(&backup, town, omittedManifest(t), ExportOptions{Backup: true})
	if err != nil {
		t.Fatalf("Export with Backup: %v", err)
	}
	if _, ok := archiveFile(t, backup.Bytes(), rel); ok {
		t.Errorf("the archive holds %s, whose only token is an object key", rel)
	}
	if !slices.Equal(sum.Omitted, []string{rel}) || sum.OmittedWhy[rel] != "value:shape" {
		t.Errorf("Omitted = %v, OmittedWhy = %q; want %s omitted whole for value:shape", sum.Omitted, sum.OmittedWhy[rel], rel)
	}
	if bytes.Contains(backup.Bytes(), []byte(omittedToken)) {
		t.Error("the backup archive holds the token key")
	}
}

// TestExportBackupKeepsTheCleanLinesOfAJSONLWithATokenKey: a .jsonl file of two clean
// lines around a line whose only token is an object key keeps the two clean lines and
// replaces the key line with its marker, so the token never reaches the archive.
func TestExportBackupKeepsTheCleanLinesOfAJSONLWithATokenKey(t *testing.T) {
	t.Parallel()
	const rel = "settings/ledger.jsonl"
	clean := `{"theme":"dark"}` + "\n"
	keyLine := `{"` + omittedToken + `":"x"}` + "\n"
	town := ledgerTown(t, rel, clean+keyLine+clean)

	var stream bytes.Buffer
	sum, err := Export(&stream, town, omittedManifest(t), ExportOptions{Backup: true})
	if err != nil {
		t.Fatalf("Export with Backup: %v", err)
	}
	want := clean + `{"backup_omitted_line":2,"rules":"value:shape"}` + "\n" + clean
	if got, ok := archiveFile(t, stream.Bytes(), rel); !ok || got != want {
		t.Errorf("archived %s = %q (present %v), want %q", rel, got, ok, want)
	}
	if bytes.Contains(stream.Bytes(), []byte(omittedToken)) {
		t.Error("the archive holds the token key")
	}
	if !slices.Equal(sum.Omitted, []string{rel}) || sum.OmittedWhy[rel] != "value:shape; 1 of 3 lines left out" {
		t.Errorf("Omitted = %v, OmittedWhy = %q; want %s listed with 1 of 3 lines left out", sum.Omitted, sum.OmittedWhy[rel], rel)
	}
}
