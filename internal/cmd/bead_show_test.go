package cmd

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// TestBeadShow drives gt bead show's command over the show read runShow uses.
func TestBeadShow(t *testing.T) {
	t.Parallel()
	readErr := errors.New("bd show gt-x: exit status 1: no issue found")
	t.Run("passes flags to the show read and returns its error", func(t *testing.T) {
		t.Parallel()
		var gotID string
		var gotArgs []string
		c := newBeadShowCmd()
		c.SetContext(context.WithValue(context.Background(), showReadContextKey{}, func(id string, args []string) (string, error) {
			gotID, gotArgs = id, args
			return "◇ gt-x · title\n", readErr
		}))
		c.SetOut(io.Discard)
		c.SetArgs([]string{"--json", "-v", "gt-x"})
		err := c.Execute()
		if !errors.Is(err, readErr) {
			t.Errorf("err = %v, want the read's error", err)
		}
		if gotID != "gt-x" || strings.Join(gotArgs, " ") != "--json -v gt-x" {
			t.Errorf("read got id %q args %v, want gt-x and the typed flags", gotID, gotArgs)
		}
	})
	t.Run("with no id each command names itself in its usage line", func(t *testing.T) {
		t.Parallel()
		for _, c := range []*cobra.Command{showCmd, beadShowCmd} {
			t.Run(c.CommandPath(), func(t *testing.T) {
				t.Parallel()
				err := runShow(c, nil)
				if err == nil || !strings.Contains(err.Error(), "Usage: "+c.CommandPath()+" <bead-id> [flags]") {
					t.Errorf("%s with no id: err = %v, want its own usage line", c.CommandPath(), err)
				}
			})
		}
	})
}

// TestShowFileMode runs the show body over a seat's task path. A file-mode seat
// is refused before any bead read, an unreadable marker returns its error, and
// a seat outside file mode still reads the bead (gt-uzpggx).
func TestShowFileMode(t *testing.T) {
	t.Parallel()
	const task = "# TASK gt-uzpggx: file mode\n\n## Goal\n\nRead the task file.\n"
	// showOver runs show over taskPath; reads counts the bead reads it ran.
	showOver := func(taskPath string, args ...string) (string, int, error) {
		reads := 0
		c := newBeadShowCmd()
		c.SetContext(context.WithValue(context.Background(), showReadContextKey{}, func(string, []string) (string, error) {
			reads++
			return "◇ gt-x · title\n", nil
		}))
		var out strings.Builder
		c.SetOut(&out)
		err := runShowAt(c, args, taskPath)
		return out.String(), reads, err
	}

	t.Run("file mode refuses, names the task file, and reads no bead", func(t *testing.T) {
		t.Parallel()
		taskPath := hookSeatFixture(t, task)
		out, reads, err := showOver(taskPath, "gt-x")
		if err == nil || !strings.Contains(err.Error(), taskPath) || !strings.Contains(err.Error(), "has no bead access") || strings.Contains(err.Error(), "Dolt") {
			t.Errorf("file-mode show err = %v, want a refusal naming %s and no bead access, without Dolt", err, taskPath)
		}
		if reads != 0 || out != "" {
			t.Errorf("file-mode show read the bead %d time(s) and wrote %q, want neither", reads, out)
		}
	})
	t.Run("file mode --help prints help and reads no bead", func(t *testing.T) {
		t.Parallel()
		out, reads, err := showOver(hookSeatFixture(t, task), "--help")
		if err != nil || !strings.Contains(out, "Usage:") || reads != 0 {
			t.Errorf("--help in file mode: out %q, reads %d, err %v; want help and no read", out, reads, err)
		}
	})
	t.Run("an unreadable mode marker returns its error and reads no bead", func(t *testing.T) {
		t.Parallel()
		taskDir := t.TempDir()
		marker := filepath.Join(taskDir, taskfile.ModeFile)
		if err := os.Mkdir(marker, 0o755); err != nil {
			t.Fatal(err)
		}
		_, reads, err := showOver(filepath.Join(taskDir, "TASK.md"), "gt-x")
		if err == nil || !strings.Contains(err.Error(), marker) || reads != 0 {
			t.Errorf("unreadable marker: err %v, reads %d; want the marker error naming %s and no read", err, reads, marker)
		}
	})
	t.Run("a seat outside file mode still reads the bead", func(t *testing.T) {
		t.Parallel()
		taskDir := t.TempDir()
		writeFile(t, filepath.Join(taskDir, taskfile.ModeFile), "dolt\n")
		out, reads, err := showOver(filepath.Join(taskDir, "TASK.md"), "gt-x")
		if err != nil || out != "◇ gt-x · title\n" || reads != 1 {
			t.Errorf("dolt-mode show: out %q, reads %d, err %v; want the bead text from one read", out, reads, err)
		}
	})
}
