package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/workspace"
)

var mailDirJSON bool

var mailDirectoryCmd = &cobra.Command{
	Use:     "directory",
	Aliases: []string{"dir", "addresses"},
	Short:   "List all valid mail recipient addresses",
	Long: `List all valid mail recipient addresses in the town.

Shows agent addresses, group addresses, queue addresses, channel addresses,
and well-known special addresses.

Examples:
  gt mail directory              # List all addresses
  gt mail directory --json       # JSON output`,
	Args: cobra.NoArgs,
	RunE: runMailDirectory,
}

// DirectoryEntry represents an address in the directory.
type DirectoryEntry struct {
	Address string `json:"address"`
	Type    string `json:"type"`
}

// mailDirectoryReport is the --json shape: the addresses, and the listing
// warnings text mode prints to stderr. A caller that never sees stderr can
// still tell a partial listing from a complete one (gt-2czgm).
type mailDirectoryReport struct {
	Addresses []DirectoryEntry `json:"addresses"`
	Warnings  []string         `json:"warnings"`
}

func init() {
	mailDirectoryCmd.Flags().BoolVar(&mailDirJSON, "json", false, "Output as JSON")
	mailCmd.AddCommand(mailDirectoryCmd)
}

func runMailDirectory(cmd *cobra.Command, args []string) error {
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}
	return writeMailDirectory(os.Stdout, os.Stderr, townDirBeads{b: beads.New(townRoot), townRoot: townRoot}, mailDirJSON)
}

// mailDirectorySource lists a town's addressable beads and its seats.
type mailDirectorySource interface {
	ListSeatNames() ([]string, error)
	ListGroupBeads() (map[string]*beads.GroupFields, error)
	ListQueueBeads() (map[string]*beads.Issue, error)
	ListChannelBeads() (map[string]*beads.ChannelFields, error)
}

// townDirBeads adapts a beads.Client and the town's intent records to
// mailDirectorySource: bead listings are free functions over the client, and
// the seats are the names the mail resolver accepts (gt-0mp1es).
type townDirBeads struct {
	b        beads.Client
	townRoot string
}

func (t townDirBeads) ListSeatNames() ([]string, error) {
	return intentSeatAddresses(t.townRoot)
}

func (t townDirBeads) ListGroupBeads() (map[string]*beads.GroupFields, error) {
	return beads.ListGroupBeads(t.b)
}

func (t townDirBeads) ListQueueBeads() (map[string]*beads.Issue, error) {
	return beads.ListQueueBeads(t.b)
}

func (t townDirBeads) ListChannelBeads() (map[string]*beads.ChannelFields, error) {
	return beads.ListChannelBeads(t.b)
}

// writeMailDirectory writes the address directory of b to out, as JSON or a
// table; listing failures are warnings on errOut, and --json carries them too.
func writeMailDirectory(out, errOut io.Writer, b mailDirectorySource, asJSON bool) error {
	var err error
	var entries []DirectoryEntry
	var warnings []string
	warn := func(format string, args ...any) {
		line := fmt.Sprintf(format, args...)
		warnings = append(warnings, line)
		fmt.Fprintln(errOut, "warning: "+line)
	}

	// 1. Seat addresses, from the town's intent records (gt-0mp1es).
	seats, err := b.ListSeatNames()
	if err != nil {
		warn("could not list agents: %v", err)
	} else {
		for _, addr := range seats {
			if addr != "" {
				entries = append(entries, DirectoryEntry{Address: addr, Type: "agent"})
			}
		}
	}

	// 2. Group addresses
	groups, err := b.ListGroupBeads()
	if err != nil {
		warn("could not list groups: %v", err)
	} else {
		for name := range groups {
			entries = append(entries, DirectoryEntry{Address: "group:" + name, Type: "group"})
		}
	}

	// 3. Queue addresses
	queues, err := b.ListQueueBeads()
	if err != nil {
		warn("could not list queues: %v", err)
	} else {
		for id, issue := range queues {
			if issue == nil {
				continue
			}
			fields := beads.ParseQueueFields(issue.Description)
			if fields.Name == "" {
				warn("queue %s has no name field, skipping", id)
				continue
			}
			entries = append(entries, DirectoryEntry{Address: "queue:" + fields.Name, Type: "queue"})
		}
	}

	// 4. Channel addresses
	channels, err := b.ListChannelBeads()
	if err != nil {
		warn("could not list channels: %v", err)
	} else {
		for name := range channels {
			entries = append(entries, DirectoryEntry{Address: "channel:" + name, Type: "channel"})
		}
	}

	// 5. Well-known addresses. Every entry here resolves: gt mail send accepts
	// --self, and parseGroupAddress accepts @town and @overseer. @crew and
	// @witnesses have no rig to scope them and parseGroupAddress rejects them,
	// so they are not listed as if they worked (gt-2czgm).
	wellKnown := []DirectoryEntry{
		{Address: "--self", Type: "well-known"},
		{Address: "@town", Type: "special"},
		{Address: "@overseer", Type: "special"},
	}
	entries = append(entries, wellKnown...)

	// Deduplicate (an address may be listed by more than one source)
	seen := make(map[string]bool)
	deduped := entries[:0]
	for _, e := range entries {
		if !seen[e.Address] {
			seen[e.Address] = true
			deduped = append(deduped, e)
		}
	}
	entries = deduped

	// Sort by type then address
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Type != entries[j].Type {
			return entries[i].Type < entries[j].Type
		}
		return entries[i].Address < entries[j].Address
	})

	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if entries == nil {
			entries = []DirectoryEntry{}
		}
		if warnings == nil {
			warnings = []string{}
		}
		return enc.Encode(mailDirectoryReport{Addresses: entries, Warnings: warnings})
	}

	// Text output grouped by type
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ADDRESS\tTYPE")
	for _, e := range entries {
		fmt.Fprintf(w, "%s\t%s\n", e.Address, e.Type)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if len(warnings) > 0 {
		fmt.Fprintf(out, "\nListed %d addresses (%d warnings)\n", len(entries), len(warnings))
	} else {
		fmt.Fprintf(out, "\nListed %d addresses\n", len(entries))
	}
	return nil
}

// intentSeatAddresses lists the mail addresses of the seats with an intent
// record under the town runtime directory at its two levels, town and rig, as
// internal/mail's resolver names them. An absent agents directory is no seats;
// any other read failure is an error, never an empty list (gt-0mp1es).
func intentSeatAddresses(townRoot string) ([]string, error) {
	base := filepath.Join(constants.TownRuntimePath(townRoot), "agents")
	var addresses []string
	dirs := []string{base}
	for len(dirs) > 0 {
		dir := dirs[0]
		dirs = dirs[1:]
		entries, err := os.ReadDir(dir)
		if err != nil {
			if dir == base && errors.Is(err, os.ErrNotExist) {
				return nil, nil
			}
			return nil, fmt.Errorf("listing intent records %q: %w", dir, err)
		}
		rig := ""
		if dir != base {
			rig = filepath.Base(dir) + "/"
		}
		for _, e := range entries {
			if e.IsDir() && dir == base {
				dirs = append(dirs, filepath.Join(dir, e.Name()))
				continue
			}
			if filepath.Ext(e.Name()) != ".json" {
				continue
			}
			address := strings.Replace(strings.TrimSuffix(e.Name(), ".json"), ".", "/", 1)
			addresses = append(addresses, rig+address)
		}
	}
	return addresses, nil
}
