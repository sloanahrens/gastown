package daemon

import (
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/townbackup"
	"github.com/steveyegge/gastown/internal/townstate"
)

const (
	// alertKeyTownStateConfigOmitted is the alert a night raises when its export
	// left the town config out for holding a credential-shaped value (gt-zz76o8).
	alertKeyTownStateConfigOmitted = "town_state_nightly:config-omitted"
	// townStateConfigName is the town-root-relative name the alert watches, as
	// the export reports it in ExportSummary.Omitted.
	townStateConfigName = "settings/config.json"
	// omittedNamesShown bounds the paths one omission log line carries, so a
	// night that omits a directory of files still logs one short line.
	omittedNamesShown = 20
	// omittedNameMax bounds one name in that line, in bytes.
	omittedNameMax = 80
	// townStateOmittedWithheldName replaces a credential-shaped omitted name.
	townStateOmittedWithheldName = "<name withheld: credential-shaped>"
	// townStateOmittedUnknown is the record's rules for a file with no reason.
	townStateOmittedUnknown = "unknown"
)

// The nightly town-state backup (gt-xg1avw): one date's backup set, exported
// and verified before it is committed. The layout, the partial-directory
// rename and rotation belong to internal/townbackup; the caller decides when a
// night runs (the scheduled-maintenance step, gt-5dgbcy). A night is committed
// only after its archive verifies, so a directory named for a date is always a
// night a restore can read.

// maintenanceTownStateBackup takes one verified town-state backup night under
// root at now. The night's date is now's date; a date that already has a night
// is left untouched and reports success.
func (d *Daemon) maintenanceTownStateBackup(root string, now time.Time) error {
	return d.takeTownStateNight(root, now, townbackup.Rotate)
}

// takeTownStateNight is maintenanceTownStateBackup with the rotation step
// injected. rotate trims root to keep nights and returns the names it removed;
// production passes townbackup.Rotate, and a test passes one that fails so the
// rotation-failure warning is driven on a platform whose root ignores the mode
// bits that would otherwise deny a removal (gt-18rrbw).
func (d *Daemon) takeTownStateNight(root string, now time.Time, rotate func(string, int) ([]string, error)) error {
	if townbackup.Taken(root, now) {
		return nil
	}
	partial := townbackup.PartialDir(root, now)
	// A partial left by a daemon that died is reused: the archive is created
	// empty and the manifest is written last, so neither a stale archive nor a
	// stale manifest can make the reused directory look complete.
	if err := preparePartialNightDir(partial, os.Chmod); err != nil {
		return err
	}
	if err := removeStaleSpills(partial, os.Remove); err != nil {
		return failedTownStateNight(partial, err)
	}
	archive := filepath.Join(partial, townbackup.ArchiveName)
	// The date, never the path: the log avoids naming the town's files, and the
	// path tells a reader nothing the configured backup root does not (gt-18rrbw).
	d.logger.Printf("scheduled_maintenance: town-state backup for %s", now.Format(time.DateOnly))

	sum, digest, err := d.exportTownStateArchive(archive, os.Chmod)
	if err != nil {
		return failedTownStateNight(partial, err)
	}
	// Counts only: the log never carries the town's file names.
	d.logger.Printf("scheduled_maintenance: town-state backup export: %s", townStateBackupCounts(sum))
	// An omission is reported, never fatal: the night still commits what the
	// export wrote, and a lost town config is the one omission that is alerted.
	// The names are logged because a backup that silently lacks a file is what
	// this line exists to prevent (gt-zz76o8).
	if len(sum.Omitted) > 0 {
		d.logger.Printf("town_state_backup: night omitted %d file(s): %s",
			len(sum.Omitted), townStateOmittedNames(sum.Omitted, sum.OmittedWhy))
	}
	// A lost town config is the one omission that must be loud, so a delivery that
	// fails is not read as raised: the night still commits and verifies, then
	// reports the failure, which the scheduled step alerts on itself. A clean night
	// clears the alert on every run (an idempotent call, once a day): no record of
	// "raised" survives a restart, and a restart-proof one is out of scope.
	var alertErr error
	if slices.Contains(sum.Omitted, townStateConfigName) {
		if err := d.escalateAlertErr(alertKeyTownStateConfigOmitted, "town_state_nightly",
			"the town config was left out of tonight's backup because it holds a credential-shaped value; the town config is not backed up"); err != nil {
			d.logger.Printf("town_state_backup: the config-omitted alert did not reach the town: %v", err)
			alertErr = fmt.Errorf("town-state backup: the town config was left out of tonight's backup and the alert did not reach the town: %w", err)
		}
	} else {
		d.clearAlerts("the night carries the town config", alertKeyTownStateConfigOmitted)
	}

	verified, err := townbackup.Verify(archive)
	if err != nil {
		return failedTownStateNight(partial, err)
	}

	// A commit that fails leaves the partial night behind; the next run reuses
	// it and rotation removes it, so the failure is the error alone.
	if _, err := townbackup.Commit(root, townbackup.Manifest{
		Taken: now, Files: verified.Files, Bytes: verified.Bytes, SHA256: digest,
	}); err != nil {
		return err
	}
	d.logger.Printf("scheduled_maintenance: town-state backup complete: %s (%d files, %d bytes)",
		now.Format(time.DateOnly), verified.Files, verified.Bytes)

	// Written only once committed: a failed night leaves the record as it was, and
	// a record that cannot be written never fails the night (gt-dpg7so).
	if err := writeTownStateOmitted(d.config.TownRoot, now, sum); err != nil {
		d.logger.Printf("town_state_backup: the omitted-files record was not written: %v", err)
	}

	removed, err := rotate(root, townbackup.Keep)
	if len(removed) > 0 {
		d.logger.Printf("scheduled_maintenance: town-state backup rotation removed %s (keeping %d)",
			strings.Join(removed, ", "), townbackup.Keep)
	}
	if err != nil {
		// The night is committed and verified; a rotation failure only costs
		// space, as the Dolt nightly backup treats it.
		d.logger.Printf("scheduled_maintenance: WARNING: town-state backup rotation: %v", err)
	}
	return alertErr
}

// townStateOmittedRecord is one night's omitted files as the attention collector
// reads them: the night's date and one entry per file left out.
type townStateOmittedRecord struct {
	Date  string                           `json:"date"`
	Files []attention.TownStateOmittedFile `json:"files"`
}

// writeTownStateOmitted records the night's omitted files for the attention
// item: every file, names in full and withheld when credential-shaped, with the
// rules the log renders. A clean night writes an empty list (gt-dpg7so). An
// empty name is refused before anything is written, and a file with no reason
// is written as unknown, since the collector reads an empty field as an error.
func writeTownStateOmitted(townRoot string, now time.Time, sum townstate.ExportSummary) error {
	files := make([]attention.TownStateOmittedFile, 0, len(sum.Omitted))
	for _, name := range sum.Omitted {
		if name == "" {
			return fmt.Errorf("an omitted file has no name; the record was left as it was")
		}
		// The rules are looked up by the real name; only the listed name is withheld.
		rules := townStateOmittedReason(sum.OmittedWhy[name])
		if rules == "" {
			rules = townStateOmittedUnknown
		}
		if townstate.NameHoldsCredential(name) {
			name = townStateOmittedWithheldName
		}
		files = append(files, attention.TownStateOmittedFile{Name: name, Rules: rules})
	}
	rec := townStateOmittedRecord{Date: now.Format(time.DateOnly), Files: files}
	return atomicfile.EnsureDirAndWriteJSON(filepath.Join(attention.Dir(townRoot), "town-state-omitted.json"), rec)
}

// preparePartialNightDir makes partial and sets its mode to 0700, which the
// create mode cannot do under the daemon's umask, nor over a partial a dead run
// left wider; the commit's rename carries the mode onto the committed night.
// chmod is the mode setter (os.Chmod in production, a refusing one in a test).
func preparePartialNightDir(partial string, chmod func(string, fs.FileMode) error) error {
	if err := os.MkdirAll(partial, 0o700); err != nil {
		return fmt.Errorf("town-state backup: creating %s: %w", partial, err)
	}
	if err := chmod(partial, 0o700); err != nil {
		return failedTownStateNight(partial, fmt.Errorf("setting the mode of %s: %w", partial, err))
	}
	return nil
}

// removeStaleSpills removes every entry of partial named with
// townstate.SpillPrefix, a spill a killed run left; other entries stay. remove
// is os.Remove in production and a refusing stub in a test.
func removeStaleSpills(partial string, remove func(string) error) error {
	entries, err := os.ReadDir(partial)
	if err != nil {
		return fmt.Errorf("reading %s for stale spills: %w", partial, err)
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), townstate.SpillPrefix) {
			continue
		}
		path := filepath.Join(partial, entry.Name())
		if err := remove(path); err != nil {
			return fmt.Errorf("removing stale spill %s: %w", path, err)
		}
	}
	return nil
}

// exportTownStateArchive writes the town root's backup set into a gzip tar at
// archive, and returns the export's counts and the archive's hex sha256. chmod
// is the mode setter (os.Chmod in production, a refusing one in a test). A
// caller removes archive's directory when it reports an error.
func (d *Daemon) exportTownStateArchive(archive string, chmod func(string, fs.FileMode) error) (townstate.ExportSummary, string, error) {
	// The archive holds the town's state, so it is 0600 under any umask. A chmod
	// narrows a stale archive a dead run left wider, which the create mode below
	// never does, and runs before the first byte reaches the file. A missing
	// archive is not a refusal: the open below creates it at 0600.
	if cerr := chmod(archive, 0o600); cerr != nil && !errors.Is(cerr, fs.ErrNotExist) {
		return townstate.ExportSummary{}, "", fmt.Errorf("setting the mode of %s: %w", archive, cerr)
	}
	f, err := os.OpenFile(archive, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return townstate.ExportSummary{}, "", err
	}
	digest := sha256.New()
	gz := gzip.NewWriter(io.MultiWriter(f, digest))
	m := &townstate.Manifest{Entries: townstate.Default().Backup()}
	sum, err := townstate.Export(gz, d.config.TownRoot, m, townStateNightOptions(archive))
	// Close both writers whatever the export did, so nothing below runs behind
	// an open descriptor; a close error is the night's only if the export
	// itself did not fail.
	if cerr := gz.Close(); cerr != nil && err == nil {
		err = fmt.Errorf("closing the gzip stream of %s: %w", archive, cerr)
	}
	if serr := f.Sync(); serr != nil && err == nil {
		err = fmt.Errorf("flushing %s: %w", archive, serr)
	}
	if cerr := f.Close(); cerr != nil && err == nil {
		err = fmt.Errorf("closing %s: %w", archive, cerr)
	}
	if err != nil {
		return sum, "", err
	}
	return sum, fmt.Sprintf("%x", digest.Sum(nil)), nil
}

// townStateNightOptions is the export options for a night's archive: the backup
// rows, with any over-bound .jsonl file spilled into the archive's own
// directory, the night's 0700 directory, so the file is filtered and kept.
func townStateNightOptions(archive string) townstate.ExportOptions {
	return townstate.ExportOptions{Backup: true, SpillDir: filepath.Dir(archive)}
}

// failedTownStateNight removes an uncommitted partial night and returns cause,
// so a failed export or verify never leaves a directory a later night would
// read as its own work in progress.
func failedTownStateNight(partial string, cause error) error {
	if err := os.RemoveAll(partial); err != nil {
		cause = fmt.Errorf("%w (and the partial directory %s could not be removed: %v)", cause, partial, err)
	}
	return fmt.Errorf("town-state backup: %w", cause)
}

// townStateOmittedNames renders a night's omitted files for the log: the first
// omittedNamesShown paths, each with the reasons that flagged it, then the count
// left out.
func townStateOmittedNames(omitted []string, why map[string]string) string {
	shown := omitted[:min(len(omitted), omittedNamesShown)]
	names := make([]string, len(shown))
	for i, name := range shown {
		names[i] = townStateOmittedName(name) + " (" + townStateOmittedReason(why[name]) + ")"
	}
	if len(omitted) <= omittedNamesShown {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s, and %d more", strings.Join(names, ", "), len(omitted)-omittedNamesShown)
}

// townStateOmittedName is one omitted file name as the log line carries it: a name
// is a file's own string and not a trusted one, so it is quoted (a newline, a
// carriage return, an escape sequence or a NUL shows escaped and one name is one
// token, never a second log line), cut to omittedNameMax bytes, and withheld
// altogether when it holds a credential-shaped value, judged on the whole name
// before the cut (gt-ea3yjo).
func townStateOmittedName(name string) string {
	if townstate.NameHoldsCredential(name) {
		return strconv.Quote(townStateOmittedWithheldName)
	}
	if len(name) > omittedNameMax {
		n := omittedNameMax
		for n > 0 && !utf8.RuneStart(name[n]) {
			n--
		}
		name = name[:n] + "..."
	}
	return strconv.Quote(name)
}

// townStateOmittedReason is an omitted file's reasons as the log carries them: the
// rule names with the bytes a quote escapes shown escaped, so a key name cannot
// break the line, and withheld when a reason holds a credential-shaped word.
func townStateOmittedReason(reason string) string {
	if townstate.NameHoldsCredential(reason) {
		return "<reason withheld: credential-shaped>"
	}
	quoted := strconv.Quote(reason)
	return quoted[1 : len(quoted)-1]
}

// townStateBackupCounts renders an export's counts for the daemon log.
// ExportSummary.String also names the manifest entries and refused links, so
// the log uses this instead: it never carries the town's names.
func townStateBackupCounts(s townstate.ExportSummary) string {
	skipped := 0
	for _, n := range s.Skipped {
		skipped += n
	}
	return fmt.Sprintf("%d files, %d directories, %d symlinks, %d bytes, %d entries skipped",
		s.Files, s.Dirs, s.Symlinks, s.Bytes, skipped)
}
