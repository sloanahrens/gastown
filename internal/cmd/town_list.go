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

var townListCmd = newTownListCmd(workspace.FindFromCwdOrError)

// townListArgPlaceholders is the argument placeholder text shown after each listed name that takes arguments.
var townListArgPlaceholders = map[string]string{
	"gate-logs": "<rig>",
	"verdicts":  "<rig> [bead]",
}

func newTownListCmd(find func() (string, error)) *cobra.Command {
	var tail int
	var match string
	long := "Print a listing of one listed town folder: names, sizes and times, never contents; with no name it prints the listed names, one per line.\n" +
		"--tail N (1 to 5000, default 200) prints at most N newest matching entries; --match RE keeps the entries a Go regexp matches (empty keeps every entry).\nNames:"
	for _, name := range townread.ListNames() {
		long += "\n" + name
		if p := townListArgPlaceholders[name]; p != "" {
			long += " " + p
		}
	}
	cmd := &cobra.Command{
		Use:          "list [name [args...]]",
		Short:        "List one listed town folder, or list the names",
		Long:         long,
		SilenceUsage: true, // a refusal prints no usage, so stdout holds the listing alone
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTownList(cmd.OutOrStdout(), args, tail, match, find)
		},
	}
	cmd.Flags().IntVar(&tail, "tail", 200, "print at most this many of the newest matching entries, 1 to 5000")
	cmd.Flags().StringVar(&match, "match", "", "keep only the entries matching this Go regexp")
	return cmd
}

func init() {
	townCmd.AddCommand(townListCmd)
}

// runTownList lists the names when args is empty; else it writes the last tail matching entries of the folder args names.
func runTownList(out io.Writer, args []string, tail int, match string, find func() (string, error)) error {
	re, err := regexp.Compile(match)
	if err != nil {
		return &ExitCodeError{Code: 1, Err: fmt.Errorf("--match is not a Go regexp: %w", err)}
	}
	if len(args) == 0 {
		if _, err := fmt.Fprintln(out, strings.Join(townread.ListNames(), "\n")); err != nil {
			return fmt.Errorf("writing the names: %w", err)
		}
		return nil
	}
	town, err := find()
	if err != nil {
		return fmt.Errorf("finding the town: %w", err)
	}
	if err := townread.List(out, town, args[0], args[1:], tail, re); err != nil {
		return fmt.Errorf("listing %s: %w", args[0], err)
	}
	return nil
}
