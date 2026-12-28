package cmd

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
)

// bead_comments.go is `gt bead comments`: a bead's comments, oldest first,
// read through the client both stores answer. It reads only.
var beadCommentsCmd = newBeadCommentsCmd()

func newBeadCommentsCmd() *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use:   "comments <id>",
		Short: "Print a bead's comments, oldest first",
		Long: `Print a bead's comments, oldest first: a "<author> at <created_at>" line
and then the text, blocks apart by a blank line. No comments prints
"no comments on <id>"; --json prints a JSON array, [] when there are none.
An id with no bead is an error, not "no comments".`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withBeadVerbs(cmd, func(bv *beadVerbs) error { return bv.comments(args[0], asJSON) })
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "Print the comments as a JSON array")
	return c
}

// comments prints a bead's comments, oldest first. An empty list asks Show, so
// an unknown id fails rather than answering "no comments"; a store error is
// returned and nothing is printed.
func (v *beadVerbs) comments(id string, asJSON bool) error {
	comments, err := v.client.Comments(id)
	if err != nil {
		return err
	}
	if len(comments) == 0 {
		if _, err := v.client.Show(id); err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(v.out).Encode([]beads.Comment{})
		}
		_, err = fmt.Fprintf(v.out, "no comments on %s\n", id)
		return err
	}
	if asJSON {
		return json.NewEncoder(v.out).Encode(comments)
	}
	blocks := make([]string, len(comments))
	for i, c := range comments {
		blocks[i] = fmt.Sprintf("%s at %s\n%s", c.Author, c.CreatedAt, c.Text)
	}
	_, err = fmt.Fprintf(v.out, "%s\n", strings.Join(blocks, "\n\n"))
	return err
}
