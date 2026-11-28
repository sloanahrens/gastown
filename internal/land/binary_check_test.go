package land

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/git"
)

// binaryReader is a CommitReader over scripted files; listErr fails its
// listing and readErr fails its blob reads, so each failure path can be driven
// on its own.
type binaryReader struct {
	files   []git.AddedFile
	blobs   map[string][]byte
	listErr error
	readErr error
}

func (r binaryReader) CommitMessages(string, string) ([]git.CommitMessage, error) {
	return nil, nil
}

func (r binaryReader) AddedFiles(string, string) ([]git.AddedFile, error) {
	return r.files, r.listErr
}

func (r binaryReader) BlobBytes(blob string) ([]byte, error) {
	if r.readErr != nil {
		return nil, r.readErr
	}
	b, ok := r.blobs[blob]
	if !ok {
		return nil, errors.New("no blob " + blob)
	}
	return b, nil
}

var errBinaryRead = errors.New("read failed")

func TestBinaryCheck(t *testing.T) {
	t.Parallel()
	// The four-byte ELF magic is all builtbinary.Find reads.
	elf := []byte("\x7fELF\x02\x01\x01")
	for _, tc := range []struct {
		name      string
		reader    binaryReader
		wantPaths []string
		wantErr   error
	}{
		{"an added executable is a rework rejection naming the file",
			binaryReader{files: []git.AddedFile{{Path: "bin/app", Blob: "b1"}}, blobs: map[string][]byte{"b1": elf}},
			[]string{`"bin/app"`}, nil},
		{"every added executable is named, even a path with a space",
			binaryReader{
				files: []git.AddedFile{{Path: "dist/tool", Blob: "b1"}, {Path: "bin/my app", Blob: "b2"}},
				blobs: map[string][]byte{"b1": elf, "b2": []byte("\xcf\xfa\xed\xfe")},
			},
			[]string{`"dist/tool"`, `"bin/my app"`}, nil},
		{"a text-only range passes",
			binaryReader{files: []git.AddedFile{{Path: "a.txt", Blob: "t1"}}, blobs: map[string][]byte{"t1": []byte("hello\n")}},
			nil, nil},
		{"a failed listing is an error and no rejection",
			binaryReader{listErr: errBinaryRead},
			nil, errBinaryRead},
		{"a failed blob read is an error and no rejection",
			binaryReader{files: []git.AddedFile{{Path: "bin/app", Blob: "b1"}}, readErr: errBinaryRead},
			nil, errBinaryRead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rej, err := BinaryCheck(tc.reader, "base", "head")
			switch {
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) || rej != nil {
					t.Fatalf("BinaryCheck = %+v, %v; want no rejection and %v", rej, err, tc.wantErr)
				}
			case len(tc.wantPaths) == 0:
				if err != nil || rej != nil {
					t.Fatalf("BinaryCheck = %+v, %v; want a passing range", rej, err)
				}
			default:
				if err != nil {
					t.Fatalf("BinaryCheck: %v", err)
				}
				if rej == nil || rej.Kind != RejectPolicy || !rej.Rework {
					t.Fatalf("BinaryCheck = %+v; want a %v rework rejection", rej, RejectPolicy)
				}
				for _, want := range append(tc.wantPaths, "every commit of the branch", "new branch from the target", "later deleting commit") {
					if !strings.Contains(rej.Reason, want) {
						t.Errorf("reason %q does not contain %q", rej.Reason, want)
					}
				}
			}
		})
	}
}
