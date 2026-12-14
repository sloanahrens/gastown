package session

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/taskfile"
)

type SandboxTaskRefreshResult int

const (
	SandboxTaskRefreshNothing SandboxTaskRefreshResult = iota
	SandboxTaskRefreshWritten
	SandboxTaskRefreshBoxesChanged
)

// SandboxTaskRefresher replaces a running sandbox seat's TASK.md with new text.
var SandboxTaskRefresher func(ctx context.Context, townRoot, session, taskText string) (SandboxTaskRefreshResult, error)

const (
	sandboxTaskPath   = sandboxHome + "/.gt/task/TASK.md"
	sandboxResultPath = sandboxOutboxDir + "/" + sandboxOutboxResult
	sandboxReadResult = `if test -f "$1"; then printf 'present\n'; cat "$1"; else printf 'absent\n'; fi`
	sandboxWriteFile  = `t="$2.tmp.$$"; cat > "$t" && chmod "$1" "$t" && mv -f "$t" "$2" || { rm -f "$t"; exit 1; }`
)

func refreshSandboxTask(ctx context.Context, townRoot, session, taskText string) (SandboxTaskRefreshResult, error) {
	return refreshSandboxTaskWith(ctx, townRoot, session, taskText, recordBackend)
}
func refreshSandboxTaskWith(ctx context.Context, townRoot, session, taskText string, backend func(string, SandboxRecord) *openshellBackend) (SandboxTaskRefreshResult, error) {
	if taskText == "" {
		return SandboxTaskRefreshNothing, fmt.Errorf("sandbox %s: new task text is empty", session)
	}
	rec, ok, err := ReadSandboxRecord(townRoot, session)
	if err != nil {
		return SandboxTaskRefreshNothing, fmt.Errorf("sandbox %s: reading its record: %w", session, err)
	}
	if !ok {
		return SandboxTaskRefreshNothing, nil
	}
	b := backend(townRoot, rec)
	old, _, err := b.cli.Exec(ctx, rec.Session, nil, []string{"cat", sandboxTaskPath}, nil)
	if err != nil {
		return SandboxTaskRefreshNothing, fmt.Errorf("sandbox %s: reading TASK.md: %w", rec.Session, err)
	}
	var lines [2][]string
	for i, text := range [2]string{string(old), taskText} {
		boxes, err := taskfile.ParseBoxes(text)
		if err != nil {
			return SandboxTaskRefreshNothing, fmt.Errorf("sandbox %s: acceptance boxes: %w", rec.Session, err)
		}
		for _, box := range boxes {
			line, _, _ := strings.Cut(box.Text, "\n")
			lines[i] = append(lines[i], line)
		}
	}
	changed := !slices.Equal(lines[0], lines[1])
	if changed {
		out, _, err := b.cli.Exec(ctx, rec.Session, nil, []string{"sh", "-c", sandboxReadResult, "sh", sandboxResultPath}, nil)
		if err != nil {
			return SandboxTaskRefreshNothing, fmt.Errorf("sandbox %s: reading result.json: %w", rec.Session, err)
		}
		if string(out) != "absent\n" {
			body, ok := strings.CutPrefix(string(out), "present\n")
			var doc map[string]json.RawMessage
			if !ok || json.Unmarshal([]byte(body), &doc) != nil || doc == nil {
				return SandboxTaskRefreshNothing, fmt.Errorf("sandbox %s: result.json is not a JSON object", rec.Session)
			}
			delete(doc, "acceptance")
			delete(doc, "ticked_boxes")
			raw, _ := json.Marshal(doc) //nolint:errcheck // decoded JSON always re-encodes
			if _, _, err := b.cli.Exec(ctx, rec.Session, nil, []string{"sh", "-c", sandboxWriteFile, "sh", "0644", sandboxResultPath}, raw); err != nil {
				return SandboxTaskRefreshNothing, fmt.Errorf("sandbox %s: writing result.json: %w", rec.Session, err)
			}
		}
	}
	if _, _, err := b.cli.Exec(ctx, rec.Session, nil, []string{"sh", "-c", sandboxWriteFile, "sh", "0444", sandboxTaskPath}, []byte(taskText)); err != nil {
		return SandboxTaskRefreshNothing, fmt.Errorf("sandbox %s: writing TASK.md: %w", rec.Session, err)
	}
	if changed {
		return SandboxTaskRefreshBoxesChanged, nil
	}
	return SandboxTaskRefreshWritten, nil
}
