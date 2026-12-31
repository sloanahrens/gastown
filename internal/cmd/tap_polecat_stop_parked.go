package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/callercwd"
	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// parkedSeatMessage is what a parked seat is told once.
const parkedSeatMessage = `polecat-stop-check: you wrote notes but no result, so nobody will read them. If you need help or a decision: gt escalate "HELP: <question>" --reason "<what you need>", then gt done --status ESCALATED. If the work is finished: gt done. Otherwise keep working.`

// parkedSeatStop blocks the Stop of a sandbox seat that wrote notes.md and no
// result.json, once: a stop_hook_active of true lets the stop through. Every
// doubt (a seat-root error, a stat that is not "not exist", stdin that is not a
// JSON object) lets it through too. Stdin is read last, so a host run never
// waits on it.
func parkedSeatStop(getenv func(string) string, seatRoot func() (string, error), stdin io.Reader, stderr io.Writer) error {
	if getenv("GT_SESSION_BACKEND") != session.BackendOpenShell {
		return nil
	}
	root, err := seatRoot()
	if err != nil || root == "" {
		return nil
	}
	dir := filepath.Join(root, outbox.Dir)
	if _, err := os.Stat(filepath.Join(dir, outbox.NotesFile)); err != nil {
		return nil // no notes, or a stat that cannot say
	}
	if _, err := os.Stat(filepath.Join(dir, outbox.ResultFile)); !errors.Is(err, fs.ErrNotExist) {
		return nil // a result is filed, or a stat that cannot say
	}
	if !parkedStopHookInactive(stdin) {
		return nil
	}
	fmt.Fprintln(stderr, parkedSeatMessage)
	return NewSilentExit(2)
}

// parkedStopHookInactive reports whether stdin is one JSON object whose
// stop_hook_active is the literal false or absent; anything else is a doubt.
func parkedStopHookInactive(stdin io.Reader) bool {
	var input map[string]json.RawMessage
	if err := json.NewDecoder(stdin).Decode(&input); err != nil || input == nil {
		return false
	}
	raw, ok := input["stop_hook_active"]
	return !ok || string(raw) == "false"
}

// parkedSeatRootOfCwd is the seat root of the hook's working directory, read as
// the file-mode stop checks beside it read it.
func parkedSeatRootOfCwd() (string, error) {
	dir, err := callercwd.Require()
	if err != nil {
		return "", err
	}
	return taskfile.FindSeatRoot(dir)
}
