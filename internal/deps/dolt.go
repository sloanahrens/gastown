package deps

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/util"
)

// MinDoltVersion is the minimum compatible dolt version for this Gas Town release.
// Update this when Gas Town requires new dolt features.
const MinDoltVersion = "2.0.7"

// DoltInstallURL is the installation page for dolt.
const DoltInstallURL = "https://github.com/dolthub/dolt#installation"

// DoltStatus represents the state of the dolt installation.
type DoltStatus int

const (
	DoltOK         DoltStatus = iota // dolt found, version compatible
	DoltNotFound                     // dolt not in PATH
	DoltTooOld                       // dolt found but version too old
	DoltExecFailed                   // dolt found but 'dolt version' failed to execute
	DoltUnknown                      // dolt version ran but output couldn't be parsed
)

// CheckDolt checks if dolt is installed and compatible.
// Returns status, the installed version (if found), and diagnostic detail
// for failure cases (stderr/error output).
func CheckDolt() (DoltStatus, string, string) {
	path, err := exec.LookPath("dolt")
	if err != nil {
		return DoltNotFound, "", ""
	}
	return checkDoltVersion(context.Background(), path, execDoltVersion, os.Stderr)
}

// checkDoltVersion bounds run to 10 seconds and classifies its result. When the
// bound ends a run that printed a complete version line, that version answers
// it and w gets one line saying so.
func checkDoltVersion(ctx context.Context, path string, run func(ctx context.Context, path string) ([]byte, error), w io.Writer) (DoltStatus, string, string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	output, err := run(ctx, path)
	if version := parseDoltVersion(string(output)); errors.Is(ctx.Err(), context.DeadlineExceeded) && version != "" && strings.Contains(string(output), "dolt version "+version+"\n") {
		fmt.Fprintf(w, "dolt version answered %s but had not exited after 10s; using that answer\n", version)
		return doltStatusFromOutput(path, []byte("dolt version "+version+"\n"), nil)
	}
	return doltStatusFromOutput(path, output, err)
}

func execDoltVersion(ctx context.Context, path string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, path, "version")
	util.SetDetachedProcessGroup(cmd)
	return cmd.CombinedOutput()
}

// doltStatusFromOutput classifies the result of running "<path> version".
func doltStatusFromOutput(path string, output []byte, err error) (DoltStatus, string, string) {
	if err != nil {
		detail := strings.TrimSpace(string(output))
		if detail == "" {
			detail = err.Error()
		}
		return DoltExecFailed, "", fmt.Sprintf("at %s: %s", path, detail)
	}

	version := parseDoltVersion(string(output))
	if version == "" {
		return DoltUnknown, "", strings.TrimSpace(string(output))
	}

	if CompareVersions(version, MinDoltVersion) < 0 {
		return DoltTooOld, version, ""
	}

	return DoltOK, version, ""
}

// parseDoltVersion extracts version from "dolt version X.Y.Z" output.
func parseDoltVersion(output string) string {
	re := regexp.MustCompile(`dolt version (\d+\.\d+\.\d+)`)
	matches := re.FindStringSubmatch(output)
	if len(matches) >= 2 {
		return matches[1]
	}
	return ""
}
