package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
)

var beadListCmd = &cobra.Command{
	Use:   "list",
	Short: "List this project's open beads, one line each",
	Long:  `Print every bead of this project whose status is not closed, one line each: <id> [P<priority>] <status> - <title>. No match prints "no beads match"; --json prints a JSON array, [] when there are none. --limit caps the count (default 50, 0 for no limit); a cut answer prints "more beads not shown (--limit N)" on stderr.`,
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return withBeadVerbs(cmd, func(bv *beadVerbs) error { return bv.list(beadListJSON, beadListLimit, cmd.ErrOrStderr()) })
	},
}

var beadListJSON bool
var beadListLimit int

func init() {
	beadListCmd.Flags().BoolVar(&beadListJSON, "json", false, "Print the beads as a JSON array")
	beadListCmd.Flags().IntVarP(&beadListLimit, "limit", "n", 50, "Most beads to print (0 for no limit)")
}

// list prints every non-closed bead. limit 0 asks for all; a negative limit is refused before any read; a positive limit asks the store for limit+1.
func (v *beadVerbs) list(asJSON bool, limit int, errOut io.Writer) error {
	if limit < 0 {
		return fmt.Errorf("--limit %d is negative; use 0 for no limit", limit)
	}
	var opts beads.ListOptions
	if limit > 0 {
		opts.Limit = limit + 1
	}
	issues, err := v.client.List(opts)
	if err != nil {
		return err
	}
	return printBeadList(v.out, errOut, issues, asJSON, limit)
}

// printBeadList writes issues to out as beadLine lines ("no beads match" when empty) or a JSON array
// ([] when empty), writes "more beads not shown (--limit N)" on errOut when cut; gt bead ready may call it.
func printBeadList(out, errOut io.Writer, issues []*beads.Issue, asJSON bool, limit int) error {
	if limit > 0 && len(issues) > limit {
		issues = issues[:limit]
		if _, err := fmt.Fprintf(errOut, "more beads not shown (--limit %d)\n", limit); err != nil {
			return err
		}
	}
	if asJSON {
		return json.NewEncoder(out).Encode(append([]*beads.Issue{}, issues...))
	}
	lines := make([]string, len(issues))
	for i, is := range issues {
		lines[i] = beadLine(is)
	}
	if len(lines) == 0 {
		lines = []string{"no beads match"}
	}
	_, err := fmt.Fprintln(out, strings.Join(lines, "\n"))
	return err
}
