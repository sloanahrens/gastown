package cmd

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/spf13/cobra"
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
