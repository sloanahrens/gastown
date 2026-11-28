package daemon

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/land"
)

// fakeRangeReader is a land.CommitReader over a scripted added-file list: a
// lander's checks read the bytes a range adds and start no process.
type fakeRangeReader struct {
	files []git.AddedFile
	blobs map[string][]byte
}

func (f fakeRangeReader) CommitMessages(string, string) ([]git.CommitMessage, error) {
	return nil, nil
}

func (f fakeRangeReader) AddedFiles(string, string) ([]git.AddedFile, error) {
	return f.files, nil
}

func (f fakeRangeReader) BlobBytes(blob string) ([]byte, error) {
	return f.blobs[blob], nil
}

// firstRejection runs every check of the rig lander's RangeChecks over r.
func firstRejection(t *testing.T, r fakeRangeReader) *land.Rejection {
	t.Helper()
	lander := newRigLander(t.TempDir(), t.TempDir())
	for i, check := range lander.RangeChecks {
		rej, err := check(r, "base", "head")
		if err != nil {
			t.Fatalf("RangeChecks[%d]: %v", i, err)
		}
		if rej != nil {
			return rej
		}
	}
	return nil
}

// TestRigLanderRefusesBuiltBinaries is gt-cdi2e3: the daemon's landing refuses
// a branch that adds a built binary before a review reads it, and passes a
// text-only range.
func TestRigLanderRefusesBuiltBinaries(t *testing.T) {
	t.Parallel()
	rej := firstRejection(t, fakeRangeReader{
		files: []git.AddedFile{{Path: "gt", Blob: "elf"}},
		blobs: map[string][]byte{"elf": []byte("\x7fELF\x02\x01\x01")},
	})
	if rej == nil {
		t.Fatal("the rig lander passed a range adding an ELF file; want the binary check to refuse it")
	}
	if !strings.Contains(rej.Reason, `"gt"`) {
		t.Errorf("rejection %q does not name the added executable", rej.Reason)
	}
	if rej := firstRejection(t, fakeRangeReader{
		files: []git.AddedFile{{Path: "README.md", Blob: "txt"}},
		blobs: map[string][]byte{"txt": []byte("# text\n")},
	}); rej != nil {
		t.Fatalf("the rig lander refused a text-only range with %+v; want every check to pass", rej)
	}
}
