package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// clusterDriftCommand is the command whose one run this parse reads, named in
// every error it raises so the reader knows which answer was refused.
const clusterDriftCommand = "gt town cluster drift"

// The exit statuses a drift run answers with: 0 in step, 1 differing, 2 cannot
// say. Every other status is refused (gt-hhsi66, gt-b7p6jn).
const (
	clusterDriftExitInStep    = 0
	clusterDriftExitDiffers   = 1
	clusterDriftExitCannotSay = 2
)

// The words the command prints when no live render has recorded its flags, and
// the cap on the stderr line an exit 2 error carries (gt-b7p6jn).
const (
	clusterDriftRecordedFlagsWords = "no live render has recorded its flags"
	clusterDriftReasonMax          = 200
)

// The words the command prints after the resource on a line that is not drift:
// a difference an exception explained, or an object not compared. They match
// driftObjectCount in internal/cmd, which skips the same lines; daemon keeps its
// own copies because it does not import internal/cmd (gt-kfiwkc).
const (
	clusterDriftExplainedMarker   = "explained: "
	clusterDriftNotComparedMarker = "not compared: "
)

// parseClusterDriftRun reads one run of gt town cluster drift: its exit status,
// its stdout, its stderr and whether the child ran at all. Exit 0 is an empty
// result whatever stdout holds. Exit 1 is the non-empty stdout lines that name
// a real difference, kept as printed, skipping explained and not-compared lines.
// Every other answer, a runErr or an exit 1 with no difference line left is an
// error with no result (gt-hhsi66). Exit 2 is the cannot-say answer, and only it
// reads stderr (gt-b7p6jn).
func parseClusterDriftRun(exit int, stdout, stderr []byte, runErr error) (clusterDriftResult, error) {
	if runErr != nil {
		return clusterDriftResult{}, fmt.Errorf("running %s: %w", clusterDriftCommand, runErr)
	}
	switch exit {
	case clusterDriftExitInStep:
		return clusterDriftResult{}, nil
	case clusterDriftExitDiffers:
		lines := clusterDriftDifferenceLines(clusterDriftLines(stdout))
		if len(lines) == 0 {
			return clusterDriftResult{}, fmt.Errorf("%s exited 1 with no difference line, so no drift can be named", clusterDriftCommand)
		}
		return clusterDriftResult{Differing: lines}, nil
	case clusterDriftExitCannotSay:
		return clusterDriftResult{}, clusterDriftCannotSayError(stdout, stderr)
	default:
		return clusterDriftResult{}, fmt.Errorf("%s exited %d, which is neither in step (0), differing (1) nor cannot say (2)", clusterDriftCommand, exit)
	}
}

// clusterDriftCannotSayError is exit 2's error: the stderr cause line past any
// beads version banner, never stdout, which holds object values. It wraps
// errNoRecordedRender when either stream says no live render has recorded its
// flags (gt-b7p6jn).
func clusterDriftCannotSayError(stdout, stderr []byte) error {
	msg := fmt.Sprintf("%s exited %d, which cannot say whether the cluster is in step", clusterDriftCommand, clusterDriftExitCannotSay)
	if reason := clusterDriftFirstLine(stderr); reason != "" {
		msg += ": " + reason
	}
	words := []byte(clusterDriftRecordedFlagsWords)
	if bytes.Contains(stdout, words) || bytes.Contains(stderr, words) {
		return fmt.Errorf("%s: %w", msg, errNoRecordedRender)
	}
	return errors.New(msg)
}

// clusterDriftFirstLine is the first stderr line past the beads version banner (a
// WARNING: line and the indented lines after it), or the first non-blank line when
// the banner is all there is, cut to clusterDriftReasonMax runes (gt-b7p6jn, gt-9xw4b4).
func clusterDriftFirstLine(stderr []byte) string {
	var first, reason string
	inBanner := false
	for _, raw := range strings.Split(string(stderr), "\n") {
		line := strings.TrimSpace(raw)
		if first == "" {
			first = line
		}
		if strings.Contains(line, "WARNING:") {
			inBanner = true
			continue
		}
		if inBanner && (strings.HasPrefix(raw, " ") || strings.HasPrefix(raw, "\t")) {
			continue
		}
		inBanner = false
		if reason == "" {
			reason = line
		}
	}
	if reason == "" {
		reason = first
	}
	if utf8.RuneCountInString(reason) > clusterDriftReasonMax {
		reason = string([]rune(reason)[:clusterDriftReasonMax])
	}
	return reason
}

// clusterDriftLines is the non-empty lines of stdout, kept exactly as printed:
// the command writes one line per difference, and a blank line names nothing.
func clusterDriftLines(stdout []byte) []string {
	var lines []string
	for _, line := range strings.Split(string(stdout), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

// clusterDriftDifferenceLines keeps only the lines that name a real difference.
// A line is cut at its first ": "; when the rest starts with the explained or
// not-compared marker the line is not drift and is skipped. The marker is tested
// only at that position, so a difference whose own text holds ": not compared: "
// is kept, and a line with no ": " is kept so the item code reads it as
// unreadable (gt-kfiwkc).
func clusterDriftDifferenceLines(lines []string) []string {
	var difference []string
	for _, line := range lines {
		_, rest, found := strings.Cut(line, ": ")
		if found && (strings.HasPrefix(rest, clusterDriftExplainedMarker) || strings.HasPrefix(rest, clusterDriftNotComparedMarker)) {
			continue
		}
		difference = append(difference, line)
	}
	return difference
}
