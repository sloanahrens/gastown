package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/callercwd"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// seatResultCap is outbox's cap on result.json (maxResultBytes), repeated here
// because the outbox package keeps it unexported.
const seatResultCap = 64 << 10

// seatResultWire is the part of result.json the Stop hook decides from.
type seatResultWire struct {
	Status     string `json:"status"`
	Submission *struct {
		Head string `json:"head"`
	} `json:"submission"`
}

// readFileSeatResult reads and decodes a file-mode seat's outbox result.json
// under seatRoot. It answers the status and submission head, with reason "" when
// the file decodes as one JSON object (the head is "" when there is no
// submission); any other case answers a reason naming what was found.
func readFileSeatResult(seatRoot string) (status, submissionHead, reason string) {
	path := filepath.Join(seatRoot, outbox.Dir, outbox.ResultFile)
	// Stat before open: opening a FIFO in place would block, and a stat tells it
	// apart without opening it.
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return "", "", "result.json is absent"
	}
	if err == nil && !info.Mode().IsRegular() {
		return "", "", "result.json is unreadable: not a regular file"
	}
	raw, err := readCapped(path)
	if err != nil {
		return "", "", "result.json is unreadable: " + err.Error()
	}
	if len(raw) > seatResultCap {
		return "", "", fmt.Sprintf("result.json is more than the %d-byte cap", seatResultCap)
	}
	var wire *seatResultWire
	if err := json.Unmarshal(raw, &wire); err != nil {
		return "", "", "result.json does not decode as one JSON object: " + err.Error()
	}
	if wire == nil {
		return "", "", "result.json is null, not one JSON object"
	}
	if wire.Submission != nil {
		submissionHead = wire.Submission.Head
	}
	return wire.Status, submissionHead, ""
}

// sandboxFileSeatNotSubmitted returns why a file-mode seat's own outbox does not
// show its work submitted at head, or "" when result.json reports status "done"
// with a submission head equal to head. An empty head never matches, so a seat
// whose worktree head could not be read is never taken as submitted.
func sandboxFileSeatNotSubmitted(seatRoot, head string) string {
	status, submissionHead, reason := readFileSeatResult(seatRoot)
	switch {
	case reason != "":
		return reason
	case head == "":
		return "the worktree head is empty"
	case status != "done":
		return fmt.Sprintf("status is %q, not done", status)
	case submissionHead == "":
		return "result.json has no submission head"
	case submissionHead != head:
		return fmt.Sprintf("submission head %q is not the worktree head %q", submissionHead, head)
	}
	return ""
}

// fileSeatFrom answers the file-mode seat root holding the working directory
// getwd gives and the head headOf reads there. With no ancestor holding a
// file-mode seat it answers "", "", nil without calling headOf; every error
// comes back as the seam gave it.
func fileSeatFrom(getwd func() (string, error), headOf func(dir string) (string, error)) (string, string, error) {
	dir, err := getwd()
	if err != nil {
		return "", "", err
	}
	root, err := taskfile.FindSeatRoot(dir)
	if err != nil || root == "" {
		return "", "", err
	}
	head, err := headOf(dir)
	return root, head, err
}

// fileSeatSubmitted answers whether this seat submitted at its worktree HEAD:
// the HEAD, and true, when a file-mode seat holds the working directory and the
// seat's own outbox result reports that HEAD submitted. A seam error, a root of
// "" (no file-mode seat), or an outbox that does not show the HEAD submitted
// answers "", false. It logs nothing and reads no agent field.
func (e sandboxSessionEnd) fileSeatSubmitted() (head string, submitted bool) {
	fileSeat := e.fileSeat
	if fileSeat == nil {
		fileSeat = func() (string, string, error) {
			return fileSeatFrom(callercwd.Require, func(dir string) (string, error) {
				return git.NewGit(dir).Rev("HEAD")
			})
		}
	}
	root, head, err := fileSeat()
	// The root check is defense in depth, not a refusal any test drives alone:
	// sandboxFileSeatNotSubmitted refuses an absent result.json too, so a root of
	// "" would come back refused anyway. It stays because an empty root would
	// otherwise have the outbox read a path relative to the working directory.
	if err != nil || root == "" {
		return "", false
	}
	if sandboxFileSeatNotSubmitted(root, head) != "" {
		return "", false
	}
	return head, true
}

// fileSeatDeferred reports whether a file-mode seat holds the working directory
// and its outbox result is deferred with no submission head.
func (e sandboxSessionEnd) fileSeatDeferred() (deferred bool) {
	fileSeat := e.fileSeat
	if fileSeat == nil {
		fileSeat = func() (string, string, error) {
			return fileSeatFrom(callercwd.Require, func(dir string) (string, error) { return git.NewGit(dir).Rev("HEAD") })
		}
	}
	root, _, err := fileSeat()
	if err != nil || root == "" {
		return false
	}
	status, head, reason := readFileSeatResult(root)
	return reason == "" && status == "deferred" && head == ""
}

// readCapped reads at most one byte past the cap from path. A file over the cap
// is then seen as over it, even one that grew after it was stat'd, and the read
// takes at most that much memory.
func readCapped(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, seatResultCap+1))
}
