package done

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/outbox"
)

// needsSplitCap is the longest needs_split reason the outbox decoder accepts
// (maxSplitBytes in internal/outbox, unexported).
const needsSplitCap = 2 << 10

// WriteNeedsSplitResult writes the deferred result of a file-mode seat whose
// branch is too large to land: needs_split holds refusal, the branch and the
// pushed short sha, and no submission or escalation is kept. It reads and writes
// as WriteDeferredResult does; a refusal over the cap is cut, the branch and sha are not.
func WriteNeedsSplitResult(read func() ([]byte, error), write func([]byte) error, beadID, refusal, branch, sha string) error {
	return WriteNeedsSplitResultWithFindings(read, write, beadID, refusal, branch, sha, nil, io.Discard)
}

// WriteNeedsSplitResultWithFindings is WriteNeedsSplitResult with findings
// appended after those held, within the outbox's limits. A finding never blocks the write.
func WriteNeedsSplitResultWithFindings(read func() ([]byte, error), write func([]byte) error, beadID, refusal, branch, sha string, findings []string, warn io.Writer) error {
	if strings.TrimSpace(branch) == "" || strings.TrimSpace(sha) == "" {
		return errors.New("the needs-split result names no branch or sha, so it is not written")
	}
	reason, err := needsSplitReason(refusal, branch, sha)
	if err != nil {
		return err
	}
	raw, err := read()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the outbox result cannot be read, so no needs-split result is written: %w", err)
	}
	var next outbox.Result
	if len(raw) > 0 {
		if next, err = outbox.Validate(raw, nil, beadID); err != nil {
			return fmt.Errorf("the outbox result does not validate, so no needs-split result is written: %w", err)
		}
	}
	next.Status, next.Submission, next.Escalation, next.NeedsSplit = outbox.StatusDeferred, nil, nil, reason
	next.Findings = appendFindings(next.Findings, findings, warn)
	encoded := outbox.Encode(beadID, next)
	if _, err := outbox.Validate(encoded, nil, beadID); err != nil {
		return fmt.Errorf("the needs-split result does not validate, so it is not written: %w", err)
	}
	if err := write(encoded); err != nil {
		return fmt.Errorf("the needs-split result cannot be written: %w", err)
	}
	return nil
}

// needsSplitReason is refusal cut from its end on a rune boundary, then a blank
// line and the branch and sha, so the whole reason fits needsSplitCap. A blank
// refusal leaves the branch and sha alone.
func needsSplitReason(refusal, branch, sha string) (string, error) {
	tail := "branch " + branch + " at " + sha
	room := needsSplitCap - len("\n\n") - len(tail)
	if room < 0 {
		return "", fmt.Errorf("the branch and sha take %d bytes, more than the %d a needs-split reason holds", len(tail), needsSplitCap)
	}
	if len(refusal) > room {
		cut := room
		for cut > 0 && !utf8.RuneStart(refusal[cut]) {
			cut--
		}
		refusal = refusal[:cut]
	}
	if strings.TrimSpace(refusal) == "" {
		return tail, nil
	}
	return refusal + "\n\n" + tail, nil
}

// NeedsSplitBranch returns the branch in the "branch <b> at <sha>" tail of a
// needs-split reason, or "" when it names none git accepts.
func NeedsSplitBranch(reason string) string {
	tail := reason
	if i := strings.LastIndex(reason, "\n\n"); i >= 0 {
		tail = reason[i+len("\n\n"):]
	}
	rest, ok := strings.CutPrefix(tail, "branch ")
	branch, sha, found := strings.Cut(rest, " at ")
	if !ok || !found || branch == "" || sha == "" || strings.ContainsAny(branch+sha, " \t\r\n") || !validBranchRef(branch) {
		return ""
	}
	return branch
}

// validBranchRef reports whether b follows git check-ref-format --branch, so a
// value read from a reason never reaches git or a bead note as a malformed ref.
func validBranchRef(b string) bool {
	if b == "" || b == "HEAD" || b == "@" || strings.HasPrefix(b, "-") ||
		strings.Contains(b, "..") || strings.Contains(b, "//") || strings.Contains(b, "@{") ||
		strings.HasPrefix(b, "/") || strings.HasSuffix(b, "/") || strings.HasSuffix(b, ".") ||
		strings.ContainsFunc(b, func(r rune) bool { return r < 0x20 || r == 0x7f || strings.ContainsRune(" ~^:?*[\\", r) }) {
		return false
	}
	for _, part := range strings.Split(b, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}
