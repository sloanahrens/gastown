package cmd

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
)

// bead_list.go is `gt bead list`: the open beads of the caller's project, one line each, through the client both stores answer. It reads only.
var beadListCmd = &cobra.Command{
	Use:   "list",
	Short: "List this project's open beads, one line each",
	Long:  `Print every bead of this project whose status is not closed, one line each: <id> [P<priority>] <status> - <title>. No match prints "no beads match".`,
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return withBeadVerbs(cmd, func(bv *beadVerbs) error { return bv.list() })
	},
}

// list prints every bead whose status is not closed (Status "" leaves out closed, Limit 0 cuts nothing); a store error is returned with nothing printed.
func (v *beadVerbs) list() error {
	issues, err := v.client.List(beads.ListOptions{Limit: 0})
	if err != nil {
		return err
	}
	lines := make([]string, len(issues))
	for i, is := range issues {
		lines[i] = beadLine(is)
	}
	if len(lines) == 0 {
		lines = []string{"no beads match"}
	}
	_, err = fmt.Fprintln(v.out, strings.Join(lines, "\n"))
	return err
}
