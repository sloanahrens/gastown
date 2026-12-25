package git

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// showFileOutcome is what each git call answers in a scripted ShowFileAtRev:
// the rev-parse that resolves the ref, the ls-tree that finds the path, and
// the show that reads it.
type showFileOutcome struct {
	revParse, show error
	content        string
	// lsTree is the failure of the ls-tree probe; listed is what it prints
	// (empty when the path is absent at the ref).
	lsTree error
	listed string
}

// showFileGit is a Git whose git calls are answered from o, so the branches of
// ShowFileBytesAtRev run without starting git. Every call's arguments are
// appended to calls when calls is not nil.
func showFileGit(t *testing.T, o showFileOutcome, calls *[][]string) *Git {
	return &Git{workDir: t.TempDir(), exec: func(c gitCall) (string, string, error) {
		if calls != nil {
			*calls = append(*calls, c.args)
		}
		switch c.args[0] {
		case "rev-parse":
			return "", "", o.revParse
		case "ls-tree":
			return o.listed, "", o.lsTree
		case "show":
			return o.content, "", o.show
		}
		return "", "", errors.New("unscripted git call: " + c.args[0])
	}}
}

// exitStatus is a git failure that carries the exit code git exited with.
type exitStatus int

func (e exitStatus) Error() string { return "exit status " + strconv.Itoa(int(e)) }
func (e exitStatus) ExitCode() int { return int(e) }

func TestShowFileBytesAtRevReturnsExactBytes(t *testing.T) {
	t.Parallel()
	const listing = "100644 blob 0123456789abcdef0123456789abcdef01234567\t.beads/config.yaml\x00"
	var calls [][]string
	g := showFileGit(t, showFileOutcome{listed: listing, content: "prefix: tk\n\n"}, &calls)
	got, err := g.ShowFileBytesAtRev("main", ".beads/config.yaml")
	if err != nil || string(got) != "prefix: tk\n\n" {
		t.Fatalf("ShowFileBytesAtRev = %q, %v; want the exact bytes", got, err)
	}
	// The probe is one ls-tree --full-tree and no cat-file runs; a listed
	// path is read by show.
	probe := []string{"ls-tree", "--full-tree", "-z", "main", "--", ":(literal).beads/config.yaml"}
	var probed, showed bool
	for _, args := range calls {
		if args[0] == "cat-file" {
			t.Fatalf("ShowFileBytesAtRev ran cat-file: %v", args)
		}
		probed = probed || slices.Equal(args, probe)
		showed = showed || args[0] == "show"
	}
	if !probed {
		t.Errorf("ShowFileBytesAtRev ran no %v probe; calls: %v", probe, calls)
	}
	if !showed {
		t.Errorf("ShowFileBytesAtRev read no show; calls: %v", calls)
	}
	text, err := g.ShowFileAtRev("main", ".beads/config.yaml")
	if err != nil || text != "prefix: tk" {
		t.Fatalf("ShowFileAtRev = %q, %v; want the trimmed text", text, err)
	}
}

func TestShowFileBytesAtRevErrors(t *testing.T) {
	t.Parallel()
	gitFailed := errors.New("git failed")
	lsTreeFailed := errors.New("ls-tree failed")
	const listing = "100644 blob 0123456789abcdef0123456789abcdef01234567\tx\x00"
	for name, tc := range map[string]struct {
		outcome showFileOutcome
		// notAtRef is true when the path is absent: the answer, not a failure.
		notAtRef bool
		// refNotFound is true when rev-parse exited 1: the ref does not resolve.
		refNotFound bool
		// wantPrefix is how the message of an error from the resolve step begins,
		// whichever way rev-parse failed; the later steps' errors have none.
		wantPrefix string
		// cause is an error the returned error must wrap, when set: the git
		// failure that a real error reports rather than hides.
		cause error
	}{
		"unresolved ref is a real error": {
			outcome:    showFileOutcome{revParse: gitFailed},
			wantPrefix: "resolving main: ",
		},
		"rev-parse exit 1 is ErrRefNotFound": {
			outcome:     showFileOutcome{revParse: exitStatus(1)},
			refNotFound: true,
			wantPrefix:  "resolving main: ",
		},
		"rev-parse exit 128 is not ErrRefNotFound": {
			outcome:    showFileOutcome{revParse: exitStatus(128)},
			wantPrefix: "resolving main: ",
		},
		"empty ls-tree listing is ErrNotAtRef": {
			outcome:  showFileOutcome{listed: ""},
			notAtRef: true,
		},
		"ls-tree fails is a real error": {
			outcome: showFileOutcome{lsTree: lsTreeFailed},
			cause:   lsTreeFailed,
		},
		"listed path whose show fails is a real error": {
			outcome: showFileOutcome{listed: listing, show: gitFailed},
			cause:   gitFailed,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := showFileGit(t, tc.outcome, nil)
			for label, read := range map[string]func() error{
				"ShowFileBytesAtRev": func() error { _, err := g.ShowFileBytesAtRev("main", "x"); return err },
				"ShowFileAtRev":      func() error { _, err := g.ShowFileAtRev("main", "x"); return err },
			} {
				err := read()
				if err == nil {
					t.Fatalf("%s succeeded, want an error", label)
				}
				if got := errors.Is(err, ErrNotAtRef); got != tc.notAtRef {
					t.Errorf("%s error is ErrNotAtRef = %v, want %v (err: %v)", label, got, tc.notAtRef, err)
				}
				if got := errors.Is(err, ErrRefNotFound); got != tc.refNotFound {
					t.Errorf("%s error is ErrRefNotFound = %v, want %v (err: %v)", label, got, tc.refNotFound, err)
				}
				if tc.cause != nil && !errors.Is(err, tc.cause) {
					t.Errorf("%s error %v does not wrap %v", label, err, tc.cause)
				}
				if !strings.HasPrefix(err.Error(), tc.wantPrefix) {
					t.Errorf("%s error message %q does not begin %q", label, err.Error(), tc.wantPrefix)
				}
			}
		})
	}
}
