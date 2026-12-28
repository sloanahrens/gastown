package cmd

import (
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/steveyegge/gastown/internal/beads"
)

var beadReadyCmd = newBeadReadyCmd()

func newBeadReadyCmd() *cobra.Command {
	var opts beads.ReadyOptions
	var asJSON bool
	c := &cobra.Command{
		Use:   "ready",
		Short: "List this project's ready beads, one line each",
		Long:  `Print every ready bead of this project, one line each: <id> [P<priority>] <status> - <title>. No ready bead prints "no ready beads"; --json prints a JSON array, [] when there are none. --limit caps the count (default 100, 0 for the whole board); a cut page prints "more beads not shown (--limit N)" on stderr.`,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withBeadVerbs(cmd, func(bv *beadVerbs) error { return bv.ready(opts, asJSON, cmd.ErrOrStderr()) })
		},
	}
	registerBeadReadyFlags(c.Flags(), &opts, &asJSON)
	return c
}
func registerBeadReadyFlags(fs *pflag.FlagSet, opts *beads.ReadyOptions, asJSON *bool) {
	fs.BoolVarP(&opts.Unassigned, "unassigned", "u", false, "Only ready beads with no assignee")
	fs.StringArrayVar(&opts.ExcludeLabels, "exclude-label", nil, "Drop ready beads carrying this label (repeatable)")
	fs.StringArrayVar(&opts.ExcludeTypes, "exclude-type", nil, "Drop ready beads of this type (repeatable)")
	fs.IntVarP(&opts.Limit, "limit", "n", 100, "Most beads to print (0 for the whole board)")
	fs.BoolVar(asJSON, "json", false, "Print the beads as a JSON array")
}

// ready prints the ready beads opts selects; a negative limit is refused before any read.
func (v *beadVerbs) ready(opts beads.ReadyOptions, asJSON bool, errOut io.Writer) error {
	if opts.Limit < 0 {
		return fmt.Errorf("--limit %d is negative; use 0 for no limit", opts.Limit)
	}
	issues, err := v.client.ReadyFiltered(opts)
	var truncated *beads.ErrReadyTruncated
	if err != nil && !errors.As(err, &truncated) {
		return err
	}
	if len(issues) == 0 && !asJSON {
		_, err = fmt.Fprintln(v.out, "no ready beads")
	} else {
		err = printBeadList(v.out, errOut, issues, asJSON, 0)
	}
	if err == nil && truncated != nil {
		if opts.Limit > 0 {
			_, err = fmt.Fprintf(errOut, "more beads not shown (--limit %d)\n", opts.Limit)
		} else {
			err = truncated
		}
	}
	return err
}
