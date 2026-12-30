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

// showCmdOver is a bead show command over the seat task at taskPath, writing to out.
func showCmdOver(taskPath string, out io.Writer, read func(string, []string) (string, error)) *cobra.Command {
	ctx := context.WithValue(context.Background(), showTaskContextKey{}, taskPath)
	c := newBeadShowCmd()
	c.SetContext(context.WithValue(ctx, showReadContextKey{}, read))
	c.SetOut(out)
	c.SetErr(io.Discard)
	return c
}

// TestBeadShow drives gt bead show's command over the show read runShow uses.
func TestBeadShow(t *testing.T) {
	t.Parallel()
	readErr := errors.New("bd show gt-x: exit status 1: no issue found")
	t.Run("passes flags to the show read and returns its error", func(t *testing.T) {
		t.Parallel()
		var gotID string
		var gotArgs []string
		taskDir := t.TempDir()
		writeFile(t, filepath.Join(taskDir, taskfile.ModeFile), "dolt\n")
		c := showCmdOver(filepath.Join(taskDir, "TASK.md"), io.Discard, func(id string, args []string) (string, error) {
			gotID, gotArgs = id, args
			return "◇ gt-x · title\n", readErr
		})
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

// TestShowFileMode runs show through Execute over a seat's task path, so runShow
// itself decides (gt-uzpggx).
func TestShowFileMode(t *testing.T) {
	t.Parallel()
	const task = "# TASK gt-uzpggx: file mode\n\n## Goal\n\nRead the task file.\n"
	run := func(taskPath string, args ...string) (string, int, error) {
		reads, out := 0, &strings.Builder{}
		c := showCmdOver(taskPath, out, func(string, []string) (string, error) {
			reads++
			return "◇ gt-x · title\n", nil
		})
		c.SetArgs(args)
		err := c.Execute()
		return out.String(), reads, err
	}

	t.Run("file mode refuses, names the task file, and reads no bead", func(t *testing.T) {
		t.Parallel()
		taskPath := hookSeatFixture(t, task)
		out, reads, err := run(taskPath, "gt-x")
		if err == nil || !strings.Contains(err.Error(), taskPath) || !strings.Contains(err.Error(), "has no bead access") || strings.Contains(err.Error(), "Dolt") {
			t.Errorf("file-mode show err = %v, want a refusal naming %s and no bead access, without Dolt", err, taskPath)
		}
		if reads != 0 || out != "" {
			t.Errorf("file-mode show read the bead %d time(s) and wrote %q, want neither", reads, out)
		}
	})
	t.Run("an unreadable mode marker returns its error and reads no bead", func(t *testing.T) {
		t.Parallel()
		taskDir := t.TempDir()
		marker := filepath.Join(taskDir, taskfile.ModeFile)
		if err := os.Mkdir(marker, 0o755); err != nil {
			t.Fatal(err)
		}
		_, reads, err := run(filepath.Join(taskDir, "TASK.md"), "gt-x")
		if err == nil || !strings.Contains(err.Error(), marker) || reads != 0 {
			t.Errorf("unreadable marker: err %v, reads %d; want the marker error naming %s and no read", err, reads, marker)
		}
	})
}
