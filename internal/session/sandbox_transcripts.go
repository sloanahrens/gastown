package session

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/agentlog"
	"github.com/steveyegge/gastown/internal/constants"
)

// A sandbox seat's Claude sessions write their transcripts inside the sandbox,
// and the sandbox is deleted when its session stops. Before it is deleted, the
// transcripts its seat wrote are copied to the town, where the seat end reads
// them for its usage record.

// sandboxProjectsDir is the Claude projects directory inside a sandbox.
const sandboxProjectsDir = sandboxHome + "/.claude/projects"

// sandboxDownloadTimeout bounds the copy a delete makes of a sandbox's transcripts.
const sandboxDownloadTimeout = 2 * time.Minute

// sandboxTranscriptCap is the most a seat's transcript copy keeps, in bytes.
const sandboxTranscriptCap int64 = 64 << 20

// sandboxTranscriptKeep is how long a seat's copy is kept. A copy is rewritten
// when its seat's sandbox is deleted, so its age is the seat's end.
const sandboxTranscriptKeep = 7 * 24 * time.Hour

// sandboxTranscriptMarker names the file at the root of a copy that the cap cut
// short. It holds how many transcripts the cap left out.
const sandboxTranscriptMarker = "skipped-by-cap"

// sandboxCreatedMarker names the file at the root of a copy that holds the creation
// time of the sandbox the copy was downloaded from. A seat's name is reused by its
// later sandboxes, so the time is what ties a copy to one sandbox.
const sandboxCreatedMarker = "sandbox-created"

// sandboxListing prints "<mtime> <size> <path>" for each transcript under the
// projects directory. find does not follow symlinks, and -type f skips them, so
// a link in the sandbox is never copied.
var sandboxListing = []string{"find", sandboxProjectsDir, "-type", "f", "-name", "*.jsonl", "-printf", `%T@ %s %p\n`}

// SandboxTranscript is one transcript the sandbox listing names.
type SandboxTranscript struct {
	remote string // the file's path inside the sandbox
	rel    string // its path under the projects directory, slash-separated
	size   int64  // bytes
	// MTime is the sandbox's modification time, which the copy keeps.
	MTime time.Time
}

// SandboxTranscriptCopyDir is the directory a seat's copied projects directory
// is downloaded into: <town>/.runtime/usage/transcripts/<rig>/<polecat>.
func SandboxTranscriptCopyDir(townRoot, rig, polecat string) string {
	return filepath.Join(townRoot, constants.DirRuntime, "usage", "transcripts", rig, polecat)
}

// SandboxTranscriptFolder is the project folder Claude Code names for a seat's
// sandbox clone, under a copied projects directory: the folder a session run in
// /sandbox/gt/<rig>/polecats/<polecat>/<rig> writes its transcripts to.
func SandboxTranscriptFolder(rig, polecat string) string {
	return agentlog.ProjectDirName(path.Join(sandboxTownRoot, rig, "polecats", polecat, rig))
}

// CopiedSandboxTranscripts lists the transcripts a seat's copy holds under the
// seat's sandbox project folder, as paths in the copy, and how many transcripts
// the cap left out of it. Only regular files are listed, since the copy comes
// from an untrusted sandbox. A missing copy holds none; a copy that cannot be
// read is an error, not an empty list, and a seat whose names are not plain
// names has no copy to name.
func CopiedSandboxTranscripts(townRoot, rig, polecat string) ([]string, int, error) {
	if !plainPathName(rig) || !plainPathName(polecat) {
		return nil, 0, fmt.Errorf("seat %q/%q names no copy: its rig or polecat is not a plain name", rig, polecat)
	}
	copyDir := SandboxTranscriptCopyDir(townRoot, rig, polecat)
	skipped, err := readSkippedByCap(copyDir)
	if err != nil {
		return nil, 0, err
	}
	dir := filepath.Join(copyDir, SandboxTranscriptFolder(rig, polecat))
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, skipped, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("reading the copied transcripts %s: %w", dir, err)
	}
	var paths []string
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		paths = append(paths, filepath.Join(dir, e.Name()))
	}
	return paths, skipped, nil
}

// readSkippedByCap reads the cap record at the root of a copy: how many of the
// seat's transcripts the cap left out. A copy with no record was not cut short.
// A record that is not a count is an error, not a copy that was not cut.
func readSkippedByCap(copyDir string) (int, error) {
	raw, err := os.ReadFile(filepath.Join(copyDir, sandboxTranscriptMarker))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("reading the cap record of the copied transcripts: %w", err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || n < 1 {
		return 0, errors.New("the cap record of the copied transcripts is not a count of the files left out")
	}
	return n, nil
}

// copySeatTranscripts copies the transcripts rec's seat wrote into the seat's
// copy directory before the sandbox is deleted. It is best effort: a failed copy
// warns once, naming the sandbox, and the delete goes on. A record that names no
// plain rig and polecat has no seat to copy for.
func (b *openshellBackend) copySeatTranscripts(rec SandboxRecord) {
	if err := b.saveSeatTranscripts(rec); err != nil {
		b.warn("%v", err)
	}
}

// saveSeatTranscripts is the copy copySeatTranscripts makes, with the failure
// that stopped it returned instead of warned. A caller that must not delete a
// sandbox whose transcripts it could not save fails on that error; a failure to
// prune the copies past their keep is still only warned, since it loses no
// transcript of this seat.
func (b *openshellBackend) saveSeatTranscripts(rec SandboxRecord) error {
	if !plainPathName(rec.Rig) || !plainPathName(rec.Polecat) {
		return nil
	}
	dest := SandboxTranscriptCopyDir(b.townRoot, rec.Rig, rec.Polecat)
	// The listing has its own timeout, so the download's starts after the local archive and prune below.
	listCtx, cancelList := context.WithTimeout(context.Background(), sandboxDownloadTimeout)
	listed, listErr := b.ListSeatTranscripts(listCtx, rec)
	cancelList()
	gone := isSandboxNotFound(listErr)
	// A gone sandbox has no transcripts to copy, so its copy stays only when an earlier delete made it from this sandbox.
	if gone && copiedFromSandbox(dest, rec.CreatedAt) {
		return nil
	}
	// The previous copy is archived before the prune, which would otherwise delete it unarchived.
	if err := archiveCopiedTranscripts(dest, SandboxTranscriptArchiveDir(b.townRoot, rec.Rig, rec.Polecat)); err != nil {
		b.warn("sandbox %s: archiving the previous transcript copy failed, so the transcripts it did not archive are cleared with it: %v", rec.Session, err)
	}
	if err := pruneTranscriptCopies(filepath.Dir(filepath.Dir(dest)), b.clock()); err != nil {
		b.warn("sandbox %s: pruning old transcript copies failed: %v", rec.Session, err)
	}
	// The archive keeps what the seat ends archive, so it is pruned by age and size here.
	archiveRoot := filepath.Dir(filepath.Dir(SandboxTranscriptArchiveDir(b.townRoot, rec.Rig, rec.Polecat)))
	if err := pruneTranscriptArchiveWith(b.archiveFSOrReal(), archiveRoot, b.clock(), sandboxTranscriptKeep, sandboxTranscriptArchiveCap); err != nil {
		b.warn("sandbox %s: pruning the transcript archive failed: %v", rec.Session, err)
	}
	if err := os.RemoveAll(dest); err != nil {
		return fmt.Errorf("sandbox %s: clearing its transcript copy failed, so it is not copied: %w", rec.Session, err)
	}
	if gone {
		return nil
	}
	if listErr != nil {
		return fmt.Errorf("sandbox %s: copying its transcripts out failed, so its seat end cannot read them: %w", rec.Session, listErr)
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return fmt.Errorf("sandbox %s: creating its transcript copy failed, so it is not copied: %w", rec.Session, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), sandboxDownloadTimeout)
	defer cancel()
	skipped, err := b.downloadSeatTranscripts(ctx, rec, listed, dest)
	if err != nil {
		// A partial copy would read as the seat's whole transcript set.
		err = errors.Join(err, os.RemoveAll(dest))
		return fmt.Errorf("sandbox %s: copying its transcripts out failed, so its seat end cannot read them: %w", rec.Session, err)
	}
	if err := writeSandboxCreatedAt(dest, rec.CreatedAt); err != nil {
		b.warn("sandbox %s: recording its creation time in its transcript copy failed, so a later delete of a gone sandbox archives this copy: %v", rec.Session, err)
	}
	if skipped > 0 {
		b.warn("sandbox %s: its transcript copy stopped at the %d-byte cap, so %d older files were left out", rec.Session, b.capLimit(), skipped)
	}
	return nil
}

// copiedFromSandbox reports whether the copy in dest was downloaded from the sandbox
// created at createdAt: its time file reads createdAt, and createdAt is set. A copy
// with no time file, an unreadable one, or one from another time is not, so the
// caller archives it rather than keep a copy that may be another sandbox's.
func copiedFromSandbox(dest string, createdAt time.Time) bool {
	if createdAt.IsZero() {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(dest, sandboxCreatedMarker))
	if err != nil {
		return false
	}
	got, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(raw)))
	return err == nil && got.Equal(createdAt)
}

// writeSandboxCreatedAt writes createdAt at the root of the copy in dest, in RFC3339Nano.
func writeSandboxCreatedAt(dest string, createdAt time.Time) error {
	return os.WriteFile(filepath.Join(dest, sandboxCreatedMarker), []byte(createdAt.Format(time.RFC3339Nano)), 0o644)
}

// capLimit is the most a seat's transcript copy keeps, in bytes.
func (b *openshellBackend) capLimit() int64 {
	if b.transcriptCap > 0 {
		return b.transcriptCap
	}
	return sandboxTranscriptCap
}

// clock is the time the copies are pruned against: the test clock when one is
// set, else the wall clock.
func (b *openshellBackend) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

// ListSeatTranscripts lists the transcripts of rec's seat under its own project
// folder inside its sandbox, so another folder's files can neither use up the
// copy's cap nor be counted as left out by it; a listing that fails or does not
// parse is an error, since a missing line would be a silently partial copy.
func (b *openshellBackend) ListSeatTranscripts(ctx context.Context, rec SandboxRecord) ([]SandboxTranscript, error) {
	out, _, err := b.cli.Exec(ctx, rec.Session, nil, sandboxListing, nil)
	if err != nil {
		return nil, fmt.Errorf("listing its transcripts: %w", err)
	}
	all, err := parseSandboxListing(string(out))
	if err != nil {
		return nil, err
	}
	return seatFolderTranscripts(all, SandboxTranscriptFolder(rec.Rig, rec.Polecat)), nil
}

// ListSeatTranscripts lists rec's seat's transcripts, building its backend from
// the record alone, so a caller with no seat lifecycle to Prepare it asks the
// read the seat end copies out.
func ListSeatTranscripts(ctx context.Context, townRoot string, rec SandboxRecord) ([]SandboxTranscript, error) {
	return recordBackend(townRoot, rec).ListSeatTranscripts(ctx, rec)
}

// seatFolderTranscripts keeps the listed transcripts under folder, the seat's
// project folder under the projects directory, its subagents' subfolders
// included.
func seatFolderTranscripts(files []SandboxTranscript, folder string) []SandboxTranscript {
	prefix := folder + "/"
	var own []SandboxTranscript
	for _, f := range files {
		if strings.HasPrefix(f.rel, prefix) {
			own = append(own, f)
		}
	}
	return own
}

// downloadSeatTranscripts downloads the listed transcripts rec's seat wrote into
// dest, one file per download, so nothing past the cap is ever written. Each file
// keeps its sandbox modification time, which the seat end reads to tell the seat's
// own transcripts from its predecessor's. It returns how many of the seat's
// transcripts the cap left out, and records that count at the root of dest.
func (b *openshellBackend) downloadSeatTranscripts(ctx context.Context, rec SandboxRecord, files []SandboxTranscript, dest string) (int, error) {
	keep, skipped := selectSandboxTranscripts(files, rec.CreatedAt, b.capLimit())
	for _, f := range keep {
		local := filepath.Join(dest, filepath.FromSlash(f.rel))
		if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
			return 0, err
		}
		if err := b.cli.Download(ctx, rec.Session, f.remote, filepath.Dir(local)); err != nil {
			return 0, err
		}
		// A download that wrote no file where it was asked to fails here, not later
		// as a seat that reads a partial copy.
		if err := os.Chtimes(local, f.MTime, f.MTime); err != nil {
			return 0, fmt.Errorf("keeping the sandbox mtime of a copied transcript: %w", err)
		}
	}
	if skipped > 0 {
		marker := filepath.Join(dest, sandboxTranscriptMarker)
		if err := os.WriteFile(marker, []byte(strconv.Itoa(skipped)+"\n"), 0o644); err != nil {
			return 0, fmt.Errorf("recording the transcripts the cap left out: %w", err)
		}
	}
	return skipped, nil
}

// parseSandboxListing reads the sandbox listing: one "<mtime> <size> <path>" line
// per transcript under the projects directory. Output that does not parse is an
// error, not a shorter list, since a missing line would be a silently partial copy.
func parseSandboxListing(out string) ([]SandboxTranscript, error) {
	var files []SandboxTranscript
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		// The listing is captured sandbox output, so an error names the field, not its value.
		fields := strings.SplitN(line, " ", 3)
		if len(fields) != 3 {
			return nil, errors.New(`sandbox transcript listing has a line that is not "<mtime> <size> <path>"`)
		}
		mtime, err := parseListingTime(fields[0])
		if err != nil {
			return nil, err
		}
		size, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || size < 0 {
			return nil, errors.New("sandbox transcript listing has a size that is not a byte count")
		}
		rel, ok := strings.CutPrefix(fields[2], sandboxProjectsDir+"/")
		if !ok || !plainTranscriptPath(rel) {
			return nil, fmt.Errorf("sandbox transcript listing has a path that is not a transcript under %s", sandboxProjectsDir)
		}
		files = append(files, SandboxTranscript{remote: fields[2], rel: rel, size: size, MTime: mtime})
	}
	return files, nil
}

// parseListingTime reads find's %T@ stamp, "<seconds>.<fraction>", to the nanosecond.
func parseListingTime(s string) (time.Time, error) {
	bad := errors.New("sandbox transcript listing has an mtime that is not a time")
	secs, frac, _ := strings.Cut(s, ".")
	sec, err := strconv.ParseInt(secs, 10, 64)
	if err != nil {
		return time.Time{}, bad
	}
	var nsec int64
	if frac != "" {
		nsec, err = strconv.ParseInt((frac + "000000000")[:9], 10, 64)
		if err != nil {
			return time.Time{}, bad
		}
	}
	return time.Unix(sec, nsec), nil
}

// plainTranscriptPath is a path under the projects directory that names a
// transcript in a project folder: each element a plain name, the last a .jsonl.
// The sandbox chooses these names, so none may step out of the copy.
func plainTranscriptPath(rel string) bool {
	parts := strings.Split(rel, "/")
	if len(parts) < 2 || !strings.HasSuffix(parts[len(parts)-1], ".jsonl") {
		return false
	}
	for _, p := range parts {
		if !plainPathName(p) {
			return false
		}
	}
	return true
}

// selectSandboxTranscripts keeps the transcripts a seat wrote: those last written
// at or after since (all of them when since is zero), newest first, while they fit
// under limit. It returns them with how many the limit left out. The cut is always
// of the oldest, and a transcript larger than the limit alone is left out at once.
func selectSandboxTranscripts(files []SandboxTranscript, since time.Time, limit int64) ([]SandboxTranscript, int) {
	var own []SandboxTranscript
	for _, f := range files {
		if since.IsZero() || !f.MTime.Before(since) {
			own = append(own, f)
		}
	}
	sort.SliceStable(own, func(i, j int) bool { return own[i].MTime.After(own[j].MTime) })
	var kept []SandboxTranscript
	var total int64
	for i, f := range own {
		// total never exceeds limit, so limit-total cannot overflow, while total+f.size
		// would wrap for a size the sandbox reported near the top of int64.
		if f.size > limit-total {
			return kept, len(own) - i
		}
		total += f.size
		kept = append(kept, f)
	}
	return kept, 0
}

// pruneTranscriptCopies removes the seat copies under root (the transcripts
// directory, laid out as <rig>/<polecat>) that have not changed for
// sandboxTranscriptKeep. A missing root holds none.
func pruneTranscriptCopies(root string, now time.Time) error {
	rigs, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading %s: %w", root, err)
	}
	var errs []error
	for _, rig := range rigs {
		if !rig.IsDir() {
			continue
		}
		seats, err := os.ReadDir(filepath.Join(root, rig.Name()))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, seat := range seats {
			p := filepath.Join(root, rig.Name(), seat.Name())
			info, err := os.Stat(p)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if now.Sub(info.ModTime()) <= sandboxTranscriptKeep {
				continue
			}
			if err := os.RemoveAll(p); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// archiveFSOrReal is the filesystem the transcript archive is pruned through: the backend's
// archiveFS with each call it leaves unset taken from the real filesystem.
func (b *openshellBackend) archiveFSOrReal() archiveFS {
	fsys := b.archiveFS
	if fsys.readDir == nil {
		fsys.readDir = osArchiveFS.readDir
	}
	if fsys.remove == nil {
		fsys.remove = osArchiveFS.remove
	}
	if fsys.info == nil {
		fsys.info = osArchiveFS.info
	}
	return fsys
}
