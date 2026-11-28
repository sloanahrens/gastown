// Package builtbinary names the executable files a branch adds.
package builtbinary

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/git"
)

// Reader supplies a branch's added files and their bytes.
type Reader interface {
	AddedFiles(base, head string) ([]git.AddedFile, error)
	BlobBytes(blob string) ([]byte, error)
}

// Find names the sorted, unrepeated ELF, Mach-O and PE paths among the files
// base..head adds, skipping testdata paths; a failed read returns no list.
func Find(r Reader, base, head string) ([]string, error) {
	files, err := r.AddedFiles(base, head)
	if err != nil {
		return nil, fmt.Errorf("listing files %s..%s adds: %w", base, head, err)
	}
	var found []string
	for _, f := range files {
		segs := strings.Split(f.Path, "/")
		if slices.Contains(segs[:len(segs)-1], "testdata") {
			continue
		}
		data, err := r.BlobBytes(f.Blob)
		if err != nil {
			return nil, fmt.Errorf("reading %q: %w", f.Path, err)
		}
		if isExecutable(data) && !slices.Contains(found, f.Path) {
			found = append(found, f.Path)
		}
	}
	slices.Sort(found)
	return found, nil
}

// executablePrefixes are the first bytes of an ELF and the five Mach-O magics.
var executablePrefixes = [][]byte{
	{0x7f, 'E', 'L', 'F'},
	{0xfe, 0xed, 0xfa, 0xce}, {0xfe, 0xed, 0xfa, 0xcf},
	{0xce, 0xfa, 0xed, 0xfe}, {0xcf, 0xfa, 0xed, 0xfe}, {0xca, 0xfe, 0xba, 0xbe},
}

// isExecutable reports an ELF or Mach-O prefix or a PE image: "MZ" and a zero byte in its first 512 bytes.
func isExecutable(data []byte) bool {
	has := func(p []byte) bool { return bytes.HasPrefix(data, p) }
	return slices.ContainsFunc(executablePrefixes, has) ||
		bytes.HasPrefix(data, []byte("MZ")) && bytes.IndexByte(data[:min(len(data), 512)], 0) >= 0
}
