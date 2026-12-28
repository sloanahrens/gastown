package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/steveyegge/gastown/internal/beads"
)

var beadListCmd = &cobra.Command{
	Use:   "list",
	Short: "List this project's open beads, one line each",
	Long: `Print this project's beads, one line each: <id> [P<priority>] <status> - <title>. By default the beads whose status is not closed; --all adds the closed ones, --status picks others. No match prints "no beads match"; --json prints a JSON array, [] when there are none. --limit caps the count (default 50, 0 for no limit); a cut answer prints "more beads not shown (--limit N)" on stderr. --label, --assignee, --type, --parent and --include-infra narrow the read.

Example:
  gt bead list --status open --assignee gastown/crew/overseer`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return withBeadVerbs(cmd, func(bv *beadVerbs) error { return bv.list(cmd.Flags(), cmd.ErrOrStderr()) })
	},
}

func init() { beadListFlags(beadListCmd.Flags()) }

func beadListFlags(f *pflag.FlagSet) {
	f.Bool("json", false, "Print the beads as a JSON array")
	f.IntP("limit", "n", 50, "Most beads to print (0 for no limit)")
	f.String("status", "", "Only beads in this status (one, or several joined by commas)")
	f.Bool("all", false, "Every status, closed beads included")
	f.StringArrayP("label", "l", nil, "Only beads carrying this label (repeatable, all must match)")
	f.String("assignee", "", "Only beads assigned to this agent")
	f.String("type", "", "Only beads of this bd issue type")
	f.String("parent", "", "Only beads whose parent is this ID")
	f.Bool("include-infra", false, "Include infrastructure beads (agent, role, message)")
}

// beadListRequestFrom maps the list flags to ListOptions, refusing a negative limit, an empty string filter and --all beside --status.
func beadListRequestFrom(f *pflag.FlagSet) (beads.ListOptions, bool, int, error) {
	var opts beads.ListOptions
	asJSON, _ := f.GetBool("json")
	limit, _ := f.GetInt("limit")
	if limit < 0 {
		return opts, asJSON, limit, fmt.Errorf("--limit %d is negative; use 0 for no limit", limit)
	}
	if limit > 0 {
		opts.Limit = limit + 1
	}
	fields := map[string]*string{"status": &opts.Status, "assignee": &opts.Assignee, "type": &opts.IssueType, "parent": &opts.Parent}
	for _, flag := range []string{"status", "assignee", "type", "parent"} {
		if *fields[flag], _ = f.GetString(flag); f.Changed(flag) && *fields[flag] == "" {
			return opts, asJSON, limit, fmt.Errorf("--%s is empty", flag)
		}
	}
	all, _ := f.GetBool("all")
	if all && f.Changed("status") {
		return opts, asJSON, limit, fmt.Errorf("--all cannot be combined with --status")
	}
	if all {
		opts.Status = "all"
	}
	labels, _ := f.GetStringArray("label")
	// GetStringArray reads a lone --label= back as no labels at all, so an empty list is an empty value too.
	if f.Changed("label") && (len(labels) == 0 || slices.Contains(labels, "")) {
		return opts, asJSON, limit, fmt.Errorf("--label is empty")
	}
	if len(labels) > 0 {
		opts.Labels = labels
	}
	opts.IncludeInfra, _ = f.GetBool("include-infra")
	return opts, asJSON, limit, nil
}

// list prints the beads matching the list flags; limit 0 asks for all, a positive limit asks the store for limit+1.
func (v *beadVerbs) list(f *pflag.FlagSet, errOut io.Writer) error {
	opts, asJSON, limit, err := beadListRequestFrom(f)
	if err != nil {
		return err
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
