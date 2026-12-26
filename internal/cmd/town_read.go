package cmd

import (
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/townread"
	"github.com/steveyegge/gastown/internal/workspace"
)

var townReadCmd = newTownReadCmd(workspace.FindFromCwdOrError)

// townReadArgPlaceholders is the argument placeholder text shown after each listed name that takes arguments.
var townReadArgPlaceholders = map[string]string{
	"daemon-log-rotated": "<stamp>",
	"gate-log":           "<rig> <log-stem>",
	"verdict":            "<rig> <bead> <sha>",
	"landings":           "<rig>",
	"plugin-log":         "<plugin>",
	"resources":          "<date>",
	"bird-report":        "<bird>",
}

func newTownReadCmd(find func() (string, error)) *cobra.Command {
	var tail int
	var match string
	long := "Print the last lines of one listed town log or record file; with no name it prints the listed names, one per line, and it reads only the files these names list.\n" +
		"--tail N (1 to 5000, default 200) prints at most N newest matching lines; --match RE keeps the lines a Go regexp matches (empty keeps every line). Reads only the files in the names list below.\n" +
		"<log-stem> is the gate log's file name without .log, as a rejection note's \"Gate log:\" path ends, and <sha> is the reviewed head, 12 or 40 characters.\nNames:"
	for _, name := range townread.Names() {
		long += "\n" + name
		if p := townReadArgPlaceholders[name]; p != "" {
			long += " " + p
		}
	}
	cmd := &cobra.Command{
		Use:          "read [name [args...]]",
		Short:        "Print lines of one listed town log or record file, or list the names",
		Long:         long,
		SilenceUsage: true, // a refusal prints no usage, so stdout holds the file's lines alone
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTownRead(cmd.OutOrStdout(), args, tail, match, find)
		},
	}
	cmd.Flags().IntVar(&tail, "tail", 200, "print at most this many of the newest matching lines, 1 to 5000")
	cmd.Flags().StringVar(&match, "match", "", "keep only the lines matching this Go regexp")
	return cmd
}

func init() {
	townCmd.AddCommand(townReadCmd)
}

// runTownRead lists the names when args is empty; else it writes the last tail matching lines of the file args names.
func runTownRead(out io.Writer, args []string, tail int, match string, find func() (string, error)) error {
	re, err := regexp.Compile(match)
	if err != nil {
		return &ExitCodeError{Code: 1, Err: fmt.Errorf("--match is not a Go regexp: %w", err)}
	}
	if len(args) == 0 {
		if _, err := fmt.Fprintln(out, strings.Join(townread.Names(), "\n")); err != nil {
			return fmt.Errorf("writing the names: %w", err)
		}
		return nil
	}
	town, err := find()
	if err != nil {
		return fmt.Errorf("finding the town: %w", err)
	}
	if err := townread.Read(out, town, args[0], args[1:], tail, re); err != nil {
		return fmt.Errorf("reading %s: %w", args[0], err)
	}
	return nil
}
