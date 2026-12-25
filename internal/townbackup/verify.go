package townbackup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/townstate"
)

// identityFile marks an archive as a town state: every night's export holds it.
const identityFile = "mayor/town.json"

// blockSize is one tar block. An archive ends with two zero blocks, and the
// tar reader reports a stream cut at a block boundary as a clean end, so Verify
// keeps the last two blocks to tell a closed archive from a truncated one.
const blockSize = 512

// maxScanBytes is the bound townstate.FlaggedContent reads under. A regular
// file larger than this is refused unread unless its name ends in .jsonl; an
// over-bound .jsonl file is read as a stream, line by line, holding at most
// the bound per line. The rule would refuse its content at the same size, so
// what the backup export writes and what Verify accepts agree.
const maxScanBytes = townstate.MaxFlaggedBytes

// maxTrailing bounds what Verify reads past the tar stream's end blocks while
// reaching the gzip trailer, so a decompression bomb cannot run unbounded. An
// export writes nothing there.
const maxTrailing = 1 << 20

// Result is what a verified archive holds: its regular files and their bytes.
type Result struct {
	Files int
	Bytes int64
}

// Verify reads the gzip tar archive at archive and reports the regular files
// it holds, refusing one it cannot read in full, one with no regular file or
// no mayor/town.json, and one carrying a secret-shaped name, content the
// backup export's rule flags, or a regular file too large to read. A file
// within the bound is judged whole by townstate.FlaggedContent, the one rule
// the backup export leaves a file out by, so an archive the export wrote is
// one Verify accepts. A .jsonl file over the bound is read as a stream, line
// by line, holding at most the bound per line: it passes when
// townstate.CheckJSONL passes it (each line blank or one JSON object with no
// finding, as the export keeps lines), and there is no judgement of its
// content as a whole, because it is streamed. Every other file over the bound
// is refused unread.
func Verify(archive string) (res Result, err error) {
	return verify(archive, maxScanBytes)
}

// verify is Verify with the bound as a parameter, so a test can drive it with a
// small one.
func verify(archive string, bound int64) (res Result, err error) {
	f, err := os.Open(archive)
	if err != nil {
		return Result{}, fmt.Errorf("verifying %s: %w", archive, err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return Result{}, fmt.Errorf("%s: not a readable gzip stream: %w", archive, err)
	}
	// The trailer is checked while the stream is read, not by Close, so a
	// close error only matters when nothing else has failed.
	defer func() {
		if cerr := gz.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("%s: closing the gzip stream: %w", archive, cerr)
		}
	}()
	tail := &tailBuffer{b: make([]byte, 2*blockSize)}
	tr := tar.NewReader(io.TeeReader(gz, tail))
	identity := false
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Result{}, fmt.Errorf("%s: reading the archive: %w", archive, err)
		}
		name, err := entryName(hdr.Name)
		if err != nil {
			return Result{}, fmt.Errorf("%s: %w", archive, err)
		}
		if townstate.SecretShape(name) {
			return Result{}, fmt.Errorf("%s: entry %s has the shape of a secret", archive, name)
		}
		// An import accepts regular files, directories and symlinks. A
		// directory holds no content and a symlink's content is its target's
		// name, so both are checked by name; a regular file's content is judged
		// below; every other type can carry content no check would see, so it is
		// refused rather than skipped (gt-2rj9jc).
		switch hdr.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeSymlink:
			if townstate.SecretShape(hdr.Linkname) {
				return Result{}, fmt.Errorf("%s: entry %s links to %s, which has the shape of a secret", archive, name, hdr.Linkname)
			}
			continue
		case tar.TypeReg, tar.TypeRegA:
		default:
			return Result{}, fmt.Errorf("%s: entry %s has type %s; verify accepts regular files, directories and symlinks", archive, name, tarTypeName(hdr.Typeflag))
		}
		res.Files++
		res.Bytes += hdr.Size
		if name == identityFile {
			identity = true
		}
		// The declared size is what the tar reader will yield. A .jsonl file
		// over the bound is read as a stream, line by line, holding at most the
		// bound per line; any other over-bound file is refused unread.
		if hdr.Size > bound {
			if err := judgeOverBound(name, hdr.Size, tr, bound); err != nil {
				return Result{}, fmt.Errorf("%s: %w", archive, err)
			}
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, bound))
		if err != nil {
			return Result{}, fmt.Errorf("%s: reading entry %s: %w", archive, name, err)
		}
		// Only a Pass is clean: FlaggedContent fails content it cannot show to be
		// clean too (a member that does not decompress, a nested member, content
		// over the bound), so a file the export would leave out is refused here.
		// The reason is the shared rule's fixed phrase: it names no value and no
		// detector family, so the entry and that phrase are the whole refusal.
		if verdict := townstate.FlaggedContent(bytes.NewReader(data)); !verdict.IsPass() {
			return Result{}, fmt.Errorf("%s: entry %s: %w", archive, name, verdict.Err())
		}
	}
	// The tar reader stops at the end blocks, before the gzip trailer, so
	// draining the stream is what catches a truncated trailer or a bad
	// checksum instead of reading the night as clean.
	n, err := io.Copy(io.Discard, io.LimitReader(gz, maxTrailing))
	if err != nil {
		return Result{}, fmt.Errorf("%s: reading the gzip stream to its end: %w", archive, err)
	}
	if n == maxTrailing {
		return Result{}, fmt.Errorf("%s: has %d or more bytes after the archive's end", archive, maxTrailing)
	}
	if !bytes.Equal(tail.b, make([]byte, len(tail.b))) {
		return Result{}, fmt.Errorf("%s: the tar stream ends without its end blocks", archive)
	}
	if res.Files == 0 {
		return Result{}, fmt.Errorf("%s: holds no regular file", archive)
	}
	if !identity {
		return Result{}, fmt.Errorf("%s: has no %s", archive, identityFile)
	}
	return res, nil
}

// judgeOverBound judges a file whose declared size is over bound: a .jsonl file is
// streamed from body through townstate.CheckJSONL and must Pass; any other is refused unread.
func judgeOverBound(name string, size int64, body io.Reader, bound int64) error {
	if !strings.HasSuffix(name, ".jsonl") {
		return fmt.Errorf("entry %s is too large to scan (%d bytes, over the %d-byte limit)", name, size, bound)
	}
	if verdict := townstate.CheckJSONL(body, int(bound)); !verdict.IsPass() {
		return fmt.Errorf("entry %s: %w", name, verdict.Err())
	}
	return nil
}

// tailBuffer keeps the last len(b) bytes written through it, so Verify can
// inspect the blocks the tar reader consumed on its way to the end.
type tailBuffer struct{ b []byte }

func (t *tailBuffer) Write(p []byte) (int, error) {
	if len(p) >= len(t.b) {
		copy(t.b, p[len(p)-len(t.b):])
		return len(p), nil
	}
	copy(t.b, t.b[len(p):])
	copy(t.b[len(t.b)-len(p):], p)
	return len(p), nil
}

// entryName refuses a tar name that cannot be a town-root-relative path, the
// rule an import applies, so a name the import refuses is not reported as a
// missing identity file instead.
func entryName(raw string) (string, error) {
	name := strings.TrimSuffix(raw, "/")
	if path.IsAbs(name) || filepath.IsAbs(name) {
		return "", fmt.Errorf("entry %s is absolute; verify accepts only paths relative to the town root", name)
	}
	for _, seg := range strings.Split(name, "/") {
		switch seg {
		case "..":
			return "", fmt.Errorf("entry %s contains ..; it would leave the town root", name)
		case "", ".":
			return "", fmt.Errorf("entry %q has an empty or %q segment", name, seg)
		}
	}
	return name, nil
}

// tarTypeName names a tar type flag for a refusal. An import accepts regular
// files, directories and symlinks, so every other type is named here instead
// of quoting a byte a terminal cannot show.
func tarTypeName(flag byte) string {
	switch flag {
	case tar.TypeLink:
		return "a hard link"
	case tar.TypeCont:
		return "a contiguous file"
	case tar.TypeGNUSparse:
		return "a sparse file"
	case tar.TypeChar:
		return "a character device"
	case tar.TypeBlock:
		return "a block device"
	case tar.TypeFifo:
		return "a fifo"
	case tar.TypeXGlobalHeader:
		return "a pax global header"
	default:
		return fmt.Sprintf("an unsupported type (0x%02x)", flag)
	}
}
