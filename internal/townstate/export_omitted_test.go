package townstate

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// omittedToken is token-shaped and built from parts, so no credential literal
// sits in this file.
const omittedToken = "sk-" + "abcdefghijklmnop1234"

// omittedManifest has one row that both the daemon's export and the backup walk,
// so one town is read both ways.
func omittedManifest(t *testing.T) *Manifest {
	t.Helper()
	m := &Manifest{Entries: []Entry{
		{Path: "settings", Owner: OwnerDaemon, Backup: true, Why: "test: a row the daemon export and the backup both walk"},
		{Path: "alpha", Owner: OwnerDaemon, Backup: true, Why: "test: a second row, walked after the first, so the list needs sorting"},
	}}
	if err := m.Validate(); err != nil {
		t.Fatalf("the test manifest: %v", err)
	}
	return m
}

func omittedTown(t *testing.T) string {
	t.Helper()
	town := t.TempDir()
	writeRegistry(t, town)
	writeStateFile(t, town, "settings/clean.json", `{"theme":"dark"}`, 0o644)
	writeStateFile(t, town, "settings/notes.json", `{"note":"run with `+omittedToken+` please"}`, 0o644)
	writeStateFile(t, town, "settings/a-notes.json", `{"note":"also `+omittedToken+`"}`, 0o644)
	writeStateFile(t, town, "alpha/x.json", `{"note":"`+omittedToken+`"}`, 0o644)
	return town
}

// TestExportBackupOmitsAndListsAFlaggedFile: a backup export leaves out a file whose
// content FlaggedContent flags, counts it under the secret class, lists its name
// in Omitted (sorted) and writes nothing of it; a clean file is written; the
// summary prints the count and no name; a non-backup export of the same town
// writes both files.
func TestExportBackupOmitsAndListsAFlaggedFile(t *testing.T) {
	t.Parallel()
	town := omittedTown(t)

	var backup bytes.Buffer
	sum, err := Export(&backup, town, omittedManifest(t), ExportOptions{Backup: true})
	if err != nil {
		t.Fatalf("Export with Backup: %v", err)
	}
	names := archiveNames(t, backup.Bytes())
	if !slices.Contains(names, "settings/clean.json") || slices.Contains(names, "settings/notes.json") || slices.Contains(names, "settings/a-notes.json") {
		t.Errorf("backup archive = %v, want the clean file and not the flagged one", names)
	}
	if !slices.Equal(sum.Omitted, []string{"alpha/x.json", "settings/a-notes.json", "settings/notes.json"}) || sum.Skipped[SkipSecret] != 3 {
		t.Errorf("Omitted = %v, SkipSecret = %d; want both flagged files listed in order and counted", sum.Omitted, sum.Skipped[SkipSecret])
	}
	line := sum.String()
	if !strings.Contains(line, "omitted 3 files whose content is flagged") || strings.Contains(line, "notes.json") || strings.Contains(line, omittedToken) {
		t.Errorf("summary = %q, want the omitted count and no name or value", line)
	}
	if bytes.Contains(backup.Bytes(), []byte(omittedToken)) {
		t.Error("the backup archive holds the credential")
	}

	var plain bytes.Buffer
	if _, err := Export(&plain, town, omittedManifest(t), ExportOptions{}); err != nil {
		t.Fatalf("Export without Backup: %v", err)
	}
	if got := archiveNames(t, plain.Bytes()); !slices.Contains(got, "settings/notes.json") || !slices.Contains(got, "settings/a-notes.json") || !slices.Contains(got, "settings/clean.json") {
		t.Errorf("non-backup archive = %v, want both files", got)
	}
}

// TestExportSummaryPrintsTheOmittedLine: the omitted line says the content is
// flagged, not that it holds a credential, uses the singular noun for one file,
// and names none.
func TestExportSummaryPrintsTheOmittedLine(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		omitted []string
		want    string
	}{
		{[]string{"settings/notes.json"}, "omitted 1 file whose content is flagged"},
		{[]string{"alpha/x.json", "settings/notes.json"}, "omitted 2 files whose content is flagged"},
	} {
		got := ExportSummary{Omitted: c.omitted}.String()
		if !strings.Contains(got, c.want) || strings.Contains(got, "credential") || strings.Contains(got, ".json") {
			t.Errorf("summary = %q, want %q, no credential and no file name", got, c.want)
		}
	}
}

// TestExportBackupFailsOnAFileItCannotRead: a file whose content cannot be read to
// check is neither written nor silently left out: the export fails naming the
// file and no value.
func TestExportBackupFailsOnAFileItCannotRead(t *testing.T) {
	t.Parallel()
	town := omittedTown(t)
	failing := func(o *townOps) {
		real := osOps().open
		opens := 0
		o.open = func(p string) (io.ReadCloser, error) {
			// The first read fails and a second would succeed: an unchecked copy
			// after the failed check would pass the export, so only the error stops it.
			if strings.HasSuffix(filepath.ToSlash(p), "/settings/clean.json") {
				if opens++; opens == 1 {
					return io.NopCloser(refuseOmittedReader{}), nil
				}
			}
			return real(p)
		}
	}

	_, err := Export(io.Discard, town, omittedManifest(t), ExportOptions{Backup: true, ops: opsWith(failing)})

	if err == nil || !strings.Contains(err.Error(), "settings/clean.json") || strings.Contains(err.Error(), omittedToken) {
		t.Fatalf("Export error = %v, want it to name settings/clean.json and hold no value", err)
	}
}

type refuseOmittedReader struct{}

func (refuseOmittedReader) Read([]byte) (int, error) {
	return 0, errors.New("the disk refused the read")
}

// TestExportBackupWritesTheBytesItChecked: the file is read once and the
// checked bytes are the ones archived. A file that is clean at the check and holds a
// gzip-nested credential at any later read cannot reach the archive, and a file
// that grew after the stat is archived at the checked length.
func TestExportBackupWritesTheBytesItChecked(t *testing.T) {
	t.Parallel()
	town := omittedTown(t)
	var nested bytes.Buffer
	outer := gzip.NewWriter(&nested)
	inner := gzip.NewWriter(outer)
	_, _ = inner.Write([]byte(`{"note":"` + omittedToken + `"}`))
	_ = inner.Close()
	_ = outer.Close()
	// The first read is longer than the file's stat size, as if it grew after the stat.
	first := `{"theme":"dark"}` + strings.Repeat(" ", 32)
	later := append(append([]byte{}, nested.Bytes()...), make([]byte, 64)...)
	changing := func(o *townOps) {
		real := osOps().open
		opens := 0
		o.open = func(p string) (io.ReadCloser, error) {
			if strings.HasSuffix(filepath.ToSlash(p), "/settings/clean.json") {
				if opens++; opens == 1 {
					return io.NopCloser(strings.NewReader(first)), nil
				}
				return io.NopCloser(bytes.NewReader(later)), nil
			}
			return real(p)
		}
	}

	var stream bytes.Buffer
	if _, err := Export(&stream, town, omittedManifest(t), ExportOptions{Backup: true, ops: opsWith(changing)}); err != nil {
		t.Fatalf("Export: %v", err)
	}

	for _, e := range readArchive(t, stream.Bytes()) {
		if e.hdr.Name == "settings/clean.json" && string(e.data) != first {
			t.Fatalf("archived %q, want the checked bytes %q", e.data, first)
		}
	}
	if bytes.Contains(stream.Bytes(), nested.Bytes()) {
		t.Fatal("the archive holds the bytes of a later read")
	}
}

// TestExportBackupReadsAKnownSizeIntoOneBuffer: a file the walk statted is read
// into one buffer of its stat size plus one byte, so a large file is not copied
// through io.ReadAll's doubling.
func TestExportBackupReadsAKnownSizeIntoOneBuffer(t *testing.T) {
	t.Parallel()
	town := omittedTown(t)
	content := strings.Repeat("a", 8192)
	writeStateFile(t, town, "settings/clean.json", content, 0o644)

	reads := &recordReadBuffers{reader: strings.NewReader(content)}
	open := func(o *townOps) {
		real := osOps().open
		o.open = func(p string) (io.ReadCloser, error) {
			if strings.HasSuffix(filepath.ToSlash(p), "/settings/clean.json") {
				return io.NopCloser(reads), nil
			}
			return real(p)
		}
	}

	if _, err := Export(io.Discard, town, omittedManifest(t), ExportOptions{Backup: true, ops: opsWith(open)}); err != nil {
		t.Fatalf("Export: %v", err)
	}
	if len(reads.lengths) == 0 || reads.lengths[0] != 8193 || slices.Max(reads.lengths) > 8193 {
		t.Fatalf("read buffer lengths = %v, want one of 8193 and none larger", reads.lengths)
	}
}

// recordReadBuffers records the length of each buffer handed to Read.
type recordReadBuffers struct {
	reader  io.Reader
	lengths []int
}

func (r *recordReadBuffers) Read(p []byte) (int, error) {
	r.lengths = append(r.lengths, len(p))
	return r.reader.Read(p)
}

// TestExportBackupOmitsAFileOverTheBound: a file larger than maxFlaggedBytes is
// left out and listed, never streamed unchecked.
func TestExportBackupOmitsAFileOverTheBound(t *testing.T) {
	t.Parallel()
	town := omittedTown(t)
	big := func(o *townOps) {
		real := osOps().open
		o.open = func(p string) (io.ReadCloser, error) {
			if strings.HasSuffix(filepath.ToSlash(p), "/settings/clean.json") {
				return io.NopCloser(io.LimitReader(zeroReader{}, maxFlaggedBytes+1)), nil
			}
			return real(p)
		}
	}

	var stream bytes.Buffer
	sum, err := Export(&stream, town, omittedManifest(t), ExportOptions{Backup: true, ops: opsWith(big)})

	if err != nil || sum.OmittedWhy["settings/clean.json"] != "over the bound" || !slices.Contains(sum.Omitted, "settings/clean.json") || slices.Contains(archiveNames(t, stream.Bytes()), "settings/clean.json") {
		t.Fatalf("Export = %v, omitted %v: want the oversize file omitted and listed", err, sum.Omitted)
	}
}

// ledgerTown is a town whose settings holds one file, rel, with content and no other.
func ledgerTown(t *testing.T, rel, content string) string {
	t.Helper()
	town := t.TempDir()
	writeRegistry(t, town)
	writeStateFile(t, town, rel, content, 0o644)
	return town
}

// archiveFile returns the bytes the archive holds for name, and whether it holds one.
func archiveFile(t *testing.T, data []byte, name string) (string, bool) {
	t.Helper()
	for _, e := range readArchive(t, data) {
		if e.hdr.Name == name {
			return string(e.data), true
		}
	}
	return "", false
}

// TestExportBackupKeepsTheCleanLinesOfAFlaggedJSONL: a flagged .jsonl file is written
// with each dropped line replaced by a marker naming its 1-based number and rule class,
// so the line count is unchanged and the clean lines stay. The file is listed with the
// lines left out and counts in Files and Bytes, markers included, not in Skipped[SkipSecret].
func TestExportBackupKeepsTheCleanLinesOfAFlaggedJSONL(t *testing.T) {
	t.Parallel()
	clean1 := `{"theme":"dark"}` + "\n"
	clean2 := `{"theme":"light"}` + "\n"
	token := `{"note":"` + omittedToken + `"}` + "\n"
	town := ledgerTown(t, "settings/ledger.jsonl", clean1+token+clean2)

	var stream bytes.Buffer
	sum, err := Export(&stream, town, omittedManifest(t), ExportOptions{Backup: true})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	want := clean1 + `{"backup_omitted_line":2,"rules":"value:shape"}` + "\n" + clean2
	if got, ok := archiveFile(t, stream.Bytes(), "settings/ledger.jsonl"); !ok || got != want {
		t.Errorf("archived ledger.jsonl = %q (present %v), want %q", got, ok, want)
	}
	if bytes.Contains(stream.Bytes(), []byte(omittedToken)) {
		t.Error("the archive holds the credential")
	}
	if !slices.Equal(sum.Omitted, []string{"settings/ledger.jsonl"}) || sum.OmittedWhy["settings/ledger.jsonl"] != "value:shape; 1 of 3 lines left out" {
		t.Errorf("Omitted = %v, OmittedWhy = %q; want the file listed with 1 of 3 lines left out", sum.Omitted, sum.OmittedWhy["settings/ledger.jsonl"])
	}
	if sum.Skipped[SkipSecret] != 0 || sum.Files != 1 || sum.Bytes != int64(len(want)) {
		t.Errorf("Skipped[SkipSecret] = %d, Files = %d, Bytes = %d; want 0, 1, %d", sum.Skipped[SkipSecret], sum.Files, sum.Bytes, len(want))
	}
}

// TestExportBackupFiltersJSONLLinesWithASmallBound: Export passes its JSONLLineBound
// to the .jsonl line filter, so a clean line longer than the bound gets an over the
// bound marker while the clean lines and the token marker stay, and the file is
// listed with both dropped lines.
func TestExportBackupFiltersJSONLLinesWithASmallBound(t *testing.T) {
	t.Parallel()
	clean1 := `{"theme":"dark"}` + "\n"
	clean2 := `{"theme":"light"}` + "\n"
	token := `{"note":"` + omittedToken + `"}` + "\n"
	long := jsonlPrefix(160)
	town := ledgerTown(t, "settings/ledger.jsonl", clean1+token+long+clean2)

	var stream bytes.Buffer
	sum, err := Export(&stream, town, omittedManifest(t), ExportOptions{Backup: true, JSONLLineBound: 128})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	want := clean1 + `{"backup_omitted_line":2,"rules":"value:shape"}` + "\n" +
		`{"backup_omitted_line":3,"rules":"over the bound"}` + "\n" + clean2
	if got, ok := archiveFile(t, stream.Bytes(), "settings/ledger.jsonl"); !ok || got != want {
		t.Errorf("archived ledger.jsonl = %q (present %v), want %q", got, ok, want)
	}
	if bytes.Contains(stream.Bytes(), []byte(omittedToken)) {
		t.Error("the archive holds the credential")
	}
	if !slices.Equal(sum.Omitted, []string{"settings/ledger.jsonl"}) || sum.OmittedWhy["settings/ledger.jsonl"] != "value:shape; 2 of 4 lines left out" {
		t.Errorf("Omitted = %v, OmittedWhy = %q; want the file listed with 2 of 4 lines left out", sum.Omitted, sum.OmittedWhy["settings/ledger.jsonl"])
	}
}

// TestExportBackupDropsALineWithATokenKey: a token-shaped object key is found only when
// the line is scanned as text, so the line is replaced by a marker. The file is flagged
// by its value line, so both flagged lines get a marker and it is judged line by line.
func TestExportBackupDropsALineWithATokenKey(t *testing.T) {
	t.Parallel()
	clean := `{"theme":"dark"}` + "\n"
	keyLine := `{"` + omittedToken + `":"x"}` + "\n"
	valueLine := `{"note":"` + omittedToken + `"}` + "\n"
	town := ledgerTown(t, "settings/ledger.jsonl", clean+keyLine+valueLine)

	var stream bytes.Buffer
	if _, err := Export(&stream, town, omittedManifest(t), ExportOptions{Backup: true}); err != nil {
		t.Fatalf("Export: %v", err)
	}
	want := clean + `{"backup_omitted_line":2,"rules":"value:shape"}` + "\n" +
		`{"backup_omitted_line":3,"rules":"value:shape"}` + "\n"
	if got, ok := archiveFile(t, stream.Bytes(), "settings/ledger.jsonl"); !ok || got != want {
		t.Errorf("archived ledger.jsonl = %q (present %v), want %q", got, ok, want)
	}
	if bytes.Contains(stream.Bytes(), []byte(omittedToken)) {
		t.Error("the archive holds the token key")
	}
}

// TestExportBackupMarkerOmitsLineKeys: a marker names the rule class only, so no
// token-shaped or credential-named key from the line reaches the archive. A token key
// is found only as text, and a file with no flagged value line passes whole, so the
// token-key case adds a value line that flags the file; both lines then get a marker.
func TestExportBackupMarkerOmitsLineKeys(t *testing.T) {
	t.Parallel()
	clean := `{"theme":"dark"}` + "\n"
	for _, c := range []struct{ name, body, want, hide string }{
		{"token key",
			`{"` + omittedToken + `":"x"}` + "\n" + `{"note":"` + omittedToken + `"}` + "\n",
			`{"backup_omitted_line":2,"rules":"value:shape"}` + "\n" + `{"backup_omitted_line":3,"rules":"value:shape"}` + "\n",
			omittedToken},
		{"credential json key", `{"api_key":"hunter2"}` + "\n", `{"backup_omitted_line":2,"rules":"json"}` + "\n", "api_key"},
		{"credential yaml key", "api_key: hunter2\n", `{"backup_omitted_line":2,"rules":"yaml"}` + "\n", "api_key"},
		{"credential env name", "API_KEY=hunter2\n", `{"backup_omitted_line":2,"rules":"env"}` + "\n", "API_KEY"},
		{"credential toml key", "api_key = hunter2\n", `{"backup_omitted_line":2,"rules":"toml"}` + "\n", "api_key"},
	} {
		town := ledgerTown(t, "settings/ledger.jsonl", clean+c.body+clean)
		var stream bytes.Buffer
		if _, err := Export(&stream, town, omittedManifest(t), ExportOptions{Backup: true}); err != nil {
			t.Fatalf("%s: Export: %v", c.name, err)
		}
		want := clean + c.want + clean
		if got, ok := archiveFile(t, stream.Bytes(), "settings/ledger.jsonl"); !ok || got != want {
			t.Errorf("%s: archived ledger.jsonl = %q (present %v), want %q", c.name, got, ok, want)
		}
		if bytes.Contains(stream.Bytes(), []byte(c.hide)) {
			t.Errorf("%s: the archive holds %q from the dropped line", c.name, c.hide)
		}
	}
}

// TestExportBackupOmitsAJSONLWithNoCleanLine: a .jsonl file whose every line is flagged
// is omitted whole, markers and all, with the whole file's reason.
func TestExportBackupOmitsAJSONLWithNoCleanLine(t *testing.T) {
	t.Parallel()
	token := `{"note":"` + omittedToken + `"}` + "\n"
	town := ledgerTown(t, "settings/ledger.jsonl", token+token)

	var stream bytes.Buffer
	sum, err := Export(&stream, town, omittedManifest(t), ExportOptions{Backup: true})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if _, ok := archiveFile(t, stream.Bytes(), "settings/ledger.jsonl"); ok {
		t.Error("the archive holds a .jsonl file whose every line is flagged")
	}
	if !slices.Equal(sum.Omitted, []string{"settings/ledger.jsonl"}) || sum.OmittedWhy["settings/ledger.jsonl"] != "value:shape" || sum.Skipped[SkipSecret] != 1 {
		t.Errorf("Omitted = %v, OmittedWhy = %q, SkipSecret = %d; want the file omitted whole", sum.Omitted, sum.OmittedWhy["settings/ledger.jsonl"], sum.Skipped[SkipSecret])
	}
}

// TestExportBackupOmitsAJSONLWhoseKeptLinesFailTogether: each line passes alone, and
// the two lines together hold a block scalar's credential, so the file is omitted whole.
func TestExportBackupOmitsAJSONLWhoseKeptLinesFailTogether(t *testing.T) {
	t.Parallel()
	town := ledgerTown(t, "settings/ledger.jsonl", "password: |\n  hunter2\n")

	var stream bytes.Buffer
	sum, err := Export(&stream, town, omittedManifest(t), ExportOptions{Backup: true})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if _, ok := archiveFile(t, stream.Bytes(), "settings/ledger.jsonl"); ok {
		t.Error("the archive holds a .jsonl file whose kept lines fail together")
	}
	if !slices.Equal(sum.Omitted, []string{"settings/ledger.jsonl"}) || sum.OmittedWhy["settings/ledger.jsonl"] != "yaml" {
		t.Errorf("Omitted = %v, OmittedWhy = %q; want the file omitted whole for yaml", sum.Omitted, sum.OmittedWhy["settings/ledger.jsonl"])
	}
}

// TestExportBackupOmitsAFlaggedFileWholeWhenItIsNotALineFile: a flagged file whose name
// does not end .jsonl, or whose content is gzip, is omitted whole, not split.
func TestExportBackupOmitsAFlaggedFileWholeWhenItIsNotALineFile(t *testing.T) {
	t.Parallel()
	clean := `{"theme":"dark"}` + "\n"
	token := `{"note":"` + omittedToken + `"}` + "\n"
	for _, c := range []struct{ rel, content string }{
		{"settings/ledger.json", clean + token + clean},
		{"settings/packed.jsonl", string(gzipBytes(t, []byte(clean+token+clean)))},
	} {
		t.Run(c.rel, func(t *testing.T) {
			t.Parallel()
			town := ledgerTown(t, c.rel, c.content)

			var stream bytes.Buffer
			sum, err := Export(&stream, town, omittedManifest(t), ExportOptions{Backup: true})
			if err != nil {
				t.Fatalf("Export: %v", err)
			}
			if _, ok := archiveFile(t, stream.Bytes(), c.rel); ok {
				t.Errorf("the archive holds %s, which is flagged and not split", c.rel)
			}
			if !slices.Equal(sum.Omitted, []string{c.rel}) || sum.OmittedWhy[c.rel] != "value:shape" {
				t.Errorf("Omitted = %v, OmittedWhy = %q; want %s omitted whole for value:shape", sum.Omitted, sum.OmittedWhy[c.rel], c.rel)
			}
		})
	}
}

// TestExportBackupOmittedWhyNamesTheRule: an omitted file's OmittedWhy entry is
// exactly its rules (at most three) or the gzip failure that flagged it, so an exact
// match also shows that no value reached the reason; a clean file has no entry.
func TestExportBackupOmittedWhyNamesTheRule(t *testing.T) {
	t.Parallel()
	var zipped bytes.Buffer
	gz := gzip.NewWriter(&zipped)
	_, _ = gz.Write([]byte(`{"api_key":"hunter2"}`))
	_ = gz.Close()
	truncated := gzipBytes(t, []byte(`{"api_key":"hunter2"}`))
	truncated = truncated[:len(truncated)-4]
	for _, c := range []struct{ rel, content, want string }{
		{"settings/env-notes.txt", "DEEPSEEK_API_KEY=abc\n", "env"},
		{"settings/many.json", `{"password":"p","token":"on","api_key":"12345","secret":"s"}`, "json"},
		{"settings/shape-notes.json", `{"note":"` + omittedToken + `"}`, "value:shape"},
		{"settings/zipped.json.gz", zipped.String(), "json"},
		{"settings/broken.json", "\x1f\x8b\x08garbage", "gzip does not decompress"},
		{"settings/truncated.json.gz", string(truncated), "gzip does not decompress to its end"},
		{"settings/tidy.json", `{"theme":"dark"}`, ""},
	} {
		t.Run(c.rel, func(t *testing.T) {
			t.Parallel()
			town := omittedTown(t)
			writeStateFile(t, town, c.rel, c.content, 0o644)
			sum, err := Export(io.Discard, town, omittedManifest(t), ExportOptions{Backup: true})
			if err != nil {
				t.Fatalf("Export: %v", err)
			}
			if why, listed := sum.OmittedWhy[c.rel]; listed != (c.want != "") || why != c.want {
				t.Errorf("OmittedWhy[%s] = %q (listed %v), want %q", c.rel, why, listed, c.want)
			}
		})
	}
}

// TestExportBackupSpillsAnOverBoundJSONL: a backup .jsonl over JSONLScanBound with
// SpillDir is filtered through the spill file and read once: flagged lines get a
// marker and the file is listed with the rules and count, a file with no line left
// out is archived and not listed, every line left out is omitted with no header, an
// empty file is written empty, and a last line cut by the stat bound gets a marker.
func TestExportBackupSpillsAnOverBoundJSONL(t *testing.T) {
	t.Parallel()
	clean1, clean2 := `{"theme":"dark"}`+"\n", `{"theme":"light"}`+"\n"
	token := `{"note":"` + omittedToken + `"}` + "\n"
	long := jsonlPrefix(160)
	for _, c := range []struct {
		name, content, read string
		empty, archived     bool
		want, why           string
	}{
		{"some lines left out", clean1 + token + clean2, "", false, true, clean1 + `{"backup_omitted_line":2,"rules":"value:shape"}` + "\n" + clean2, "value:shape; 1 of 3 lines left out"},
		{"no line left out", clean1 + clean2, "", false, true, clean1 + clean2, ""},
		{"every line left out", token + token, "", false, false, "", "value:shape"},
		{"empty file", clean1, "", true, true, "", ""},
		{"last line cut by the bound", clean1 + `{"pad":"aaaa`, clean1 + long + clean2, false, true, clean1 + `{"backup_omitted_line":2,"rules":"not a JSON line"}` + "\n", "not a JSON line; 1 of 2 lines left out"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir, opens := t.TempDir(), 0
			realOpen := osOps().open
			over := func(o *townOps) {
				o.open = func(p string) (io.ReadCloser, error) {
					if !strings.HasSuffix(filepath.ToSlash(p), "ledger.jsonl") {
						return realOpen(p)
					}
					opens++
					if c.empty || c.read != "" {
						return io.NopCloser(strings.NewReader(c.read)), nil
					}
					return realOpen(p)
				}
			}
			var stream bytes.Buffer
			sum, err := Export(&stream, ledgerTown(t, "settings/ledger.jsonl", c.content), omittedManifest(t), ExportOptions{Backup: true, JSONLScanBound: 16, SpillDir: dir, ops: opsWith(over)})
			if err != nil {
				t.Fatalf("Export: %v", err)
			}
			got, ok := archiveFile(t, stream.Bytes(), "settings/ledger.jsonl")
			listed := slices.Contains(sum.Omitted, "settings/ledger.jsonl")
			wantSkipped := 0
			if !c.archived {
				wantSkipped = 1
			}
			if opens != 1 || ok != c.archived || got != c.want || listed != (c.why != "") || sum.OmittedWhy["settings/ledger.jsonl"] != c.why || sum.Skipped[SkipSecret] != wantSkipped {
				t.Errorf("opens %d, archive %q (present %v), Omitted %v, why %q, SkipSecret %d; want once, %q (present %v), listed %v with %q, %d", opens, got, ok, sum.Omitted, sum.OmittedWhy["settings/ledger.jsonl"], sum.Skipped[SkipSecret], c.want, c.archived, c.why != "", c.why, wantSkipped)
			}
		})
	}
}

// TestExportBackupSpilledJSONLErrors: every failure of a spilled .jsonl backup —
// open, spill, source close, header write, body copy and cleanup — returns its
// error naming the file, joined with an earlier one, and leaves SpillDir empty.
func TestExportBackupSpilledJSONLErrors(t *testing.T) {
	t.Parallel()
	content := `{"theme":"dark"}` + "\n" + `{"theme":"light"}` + "\n"
	errOpen, errSpill := errors.New("open failed"), errors.New("spill failed")
	errClose, errWrite, errCleanup := errors.New("close failed"), errors.New("write failed"), errors.New("cleanup failed")
	cleanupClose := func(o *townOps) { o.createTemp = spillOps(nil, nil, nil, errCleanup).createTemp }
	for _, c := range []struct {
		name  string
		ops   func(*townOps)
		w     io.Writer
		wants []error
		msg   string
	}{
		{"open fails", func(o *townOps) {
			real := o.open
			o.open = func(p string) (io.ReadCloser, error) {
				if strings.HasSuffix(filepath.ToSlash(p), "ledger.jsonl") {
					return nil, errOpen
				}
				return real(p)
			}
		}, io.Discard, []error{errOpen}, ""},
		{"spill fails and close is joined", func(o *townOps) {
			real := o.open
			o.open = func(p string) (io.ReadCloser, error) {
				if filepath.Base(p) == "ledger.jsonl" {
					return closeFailer{strings.NewReader(content)}, nil
				}
				return real(p)
			}
			o.createTemp = func(string) (spillFile, error) { return nil, errSpill }
		}, io.Discard, []error{errSpill, errClose}, ""},
		{"source close fails", func(o *townOps) {
			real := o.open
			o.open = func(p string) (io.ReadCloser, error) {
				if filepath.Base(p) == "ledger.jsonl" {
					return closeFailer{strings.NewReader(content)}, nil
				}
				return real(p)
			}
		}, io.Discard, []error{errClose}, ""},
		// The settings/ directory header takes the first 512 bytes, so n 512 fails
		// the ledger's header write and n 1024 lets both headers through to the body.
		{"header write fails and cleanup is joined", cleanupClose, &failAfterWriter{n: 512}, []error{errWrite, errCleanup}, "writing the archive header for settings/ledger.jsonl"},
		{"body copy fails", func(*townOps) {}, &failAfterWriter{n: 1024}, []error{errWrite}, "copying settings/ledger.jsonl into the archive"},
		{"cleanup fails", cleanupClose, io.Discard, []error{errCleanup}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			_, err := Export(c.w, ledgerTown(t, "settings/ledger.jsonl", content), omittedManifest(t), ExportOptions{Backup: true, JSONLScanBound: 16, SpillDir: dir, ops: opsWith(c.ops)})
			if err == nil || !strings.Contains(err.Error(), "settings/ledger.jsonl") {
				t.Fatalf("Export error = %v, want it to name settings/ledger.jsonl", err)
			}
			for _, want := range c.wants {
				if !errors.Is(err, want) && !strings.Contains(err.Error(), want.Error()) {
					t.Errorf("Export error = %v, want it to be %v", err, want)
				}
			}
			if c.msg != "" && !strings.Contains(err.Error(), c.msg) {
				t.Errorf("Export error = %v, want it to hold %q", err, c.msg)
			}
			if entries, rerr := os.ReadDir(dir); rerr != nil || len(entries) != 0 {
				t.Errorf("SpillDir entries = %v, error %v; want empty", entries, rerr)
			}
		})
	}
}

// TestExportBackupDoesNotSpillAFileAtTheBoundOrNotJSONL: with SpillDir set, a
// .json file over JSONLScanBound and a .jsonl file exactly at it take the
// in-memory path and are archived whole.
func TestExportBackupDoesNotSpillAFileAtTheBoundOrNotJSONL(t *testing.T) {
	t.Parallel()
	clean := `{"theme":"dark"}` + "\n"
	pretty := "{\n\t\"theme\": \"dark\"\n}\n"
	for _, c := range []struct{ rel, content string }{
		{"settings/ledger.json", pretty},
		{"settings/ledger.jsonl", clean},
	} {
		t.Run(c.rel, func(t *testing.T) {
			t.Parallel()
			ops := opsWith(func(o *townOps) {
				o.createTemp = func(string) (spillFile, error) {
					t.Error("createTemp was called for a file the spill does not take")
					return nil, errors.New("must not spill")
				}
			})
			var stream bytes.Buffer
			sum, err := Export(&stream, ledgerTown(t, c.rel, c.content), omittedManifest(t), ExportOptions{Backup: true, JSONLScanBound: int64(len(clean)), SpillDir: t.TempDir(), ops: ops})
			if err != nil {
				t.Fatalf("Export: %v", err)
			}
			if got, ok := archiveFile(t, stream.Bytes(), c.rel); !ok || got != c.content || len(sum.Omitted) != 0 {
				t.Errorf("%s archived %q (present %v), Omitted %v; want the whole file", c.rel, got, ok, sum.Omitted)
			}
		})
	}
}

// TestExportBackupOmitsAnOverBoundJSONLWithNoSpillDir: with no SpillDir an
// over-bound .jsonl file is omitted as over the bound, as today.
func TestExportBackupOmitsAnOverBoundJSONLWithNoSpillDir(t *testing.T) {
	t.Parallel()
	over := func(o *townOps) {
		real := osOps().open
		o.open = func(p string) (io.ReadCloser, error) {
			if filepath.Base(p) == "ledger.jsonl" {
				return io.NopCloser(io.LimitReader(zeroReader{}, maxFlaggedBytes+1)), nil
			}
			return real(p)
		}
	}
	sum, err := Export(io.Discard, ledgerTown(t, "settings/ledger.jsonl", `{"theme":"dark"}`+"\n"), omittedManifest(t), ExportOptions{Backup: true, JSONLScanBound: 8, ops: opsWith(over)})
	if err != nil || !slices.Equal(sum.Omitted, []string{"settings/ledger.jsonl"}) || sum.OmittedWhy["settings/ledger.jsonl"] != "over the bound" {
		t.Fatalf("Export = %v, Omitted = %v, OmittedWhy = %q; want the file omitted over the bound", err, sum.Omitted, sum.OmittedWhy["settings/ledger.jsonl"])
	}
}
