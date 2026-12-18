package beads

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beadsql"
)

// Typed wrappers over the bd maintenance subcommands (config, sql, stats,
// init, mol wisp) that callers outside this package used to build as raw
// argv. On a wrapper from NewPlain they send exactly the argv those call
// sites sent.

// ConfigGet returns the value of a bd config key, or "" when it is not set
// (bd prints "<key> (not set)" and exits 0). Informational "Note:" lines bd
// may print are skipped (ParseConfigOutput).
func (b *Beads) ConfigGet(key string) (string, error) {
	store, err := b.trackerStore()
	if err != nil {
		return "", err
	}
	if store != nil {
		return store.ConfigGet(key)
	}
	out, err := b.run("config", "get", key)
	if err != nil {
		return "", err
	}
	return ParseConfigOutput(out), nil
}

// ConfigSet sets a bd config key, or the tracker store's key on a tracker rig.
func (b *Beads) ConfigSet(key, value string) error {
	store, err := b.trackerStore()
	if err != nil {
		return err
	}
	if store != nil {
		return store.ConfigSet(key, value)
	}
	_, err = b.run("config", "set", key, value)
	return err
}

// SetIssuePrefix sets the database's issue_prefix, for a database whose prefix
// is unset or stale. prefix is gastown's form, without the trailing hyphen
// ("gt", "be").
//
// It runs bd rename-prefix --config-only, the one verb that writes that cell:
// bd config set refuses issue_prefix, and a plain rename rewrites every issue
// id (beads be-qr3). bd refuses that rename when an existing id would have to
// be rewritten, and the refusal is what the caller gets — a prefix the ids
// disagree with is not a state to write silently (gt-fcxe9.11).
func (b *Beads) SetIssuePrefix(prefix string) error {
	_, err := b.run("rename-prefix", "--config-only", prefix+"-")
	return err
}

// SQLCSV runs a declared read through bd sql --csv and returns its records,
// header row included. Only stdout is parsed: bd writes diagnostics to
// stderr, and merging them into the CSV breaks it (gt-m7t).
func (b *Beads) SQLCSV(query beadsql.Query) ([][]string, error) {
	args, err := query.BdArgs("--csv")
	if err != nil {
		return nil, err
	}
	out, err := b.run(args...)
	if err != nil {
		return nil, err
	}
	records, err := csv.NewReader(bytes.NewReader(out)).ReadAll()
	if err != nil {
		return nil, fmt.Errorf("csv parse: %w", err)
	}
	return records, nil
}

// CountIssues returns how many rows the issues table holds, closed issues
// included and wisps (their own table) not. On a tracker-backed rig the tracker
// store answers and bd does not run.
func (b *Beads) CountIssues() (int, error) {
	store, err := b.trackerStore()
	if err != nil {
		return 0, err
	}
	if store != nil {
		return store.CountIssues()
	}
	records, err := b.SQLCSV(beadsql.IssueCount())
	if err != nil {
		return 0, err
	}
	if len(records) < 2 || len(records[1]) == 0 {
		return 0, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(records[1][0]))
	if err != nil {
		return 0, fmt.Errorf("bd sql count: %q is not a number", records[1][0])
	}
	return n, nil
}

// StatsJSON returns bd stats --json. A caller that only needs to know bd
// can open the database checks the error. On a tracker-backed rig the tracker
// store answers and bd does not run.
func (b *Beads) StatsJSON() ([]byte, error) {
	store, err := b.trackerStore()
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.StatsJSON()
	}
	return b.run("stats", "--json")
}

// InitOptions describe a bd init of a server-mode database.
type InitOptions struct {
	Prefix       string // --prefix, when set
	Database     string // --database, when set
	ServerHost   string // --server-host, when set (bd defaults to 127.0.0.1)
	ServerPort   int    // --server-port, when non-zero
	Force        bool   // --force: re-initialize over an existing database
	DestroyToken string // --destroy-token, the confirmation --force requires
	// SkipAgents (--skip-agents) leaves out bd's editor-agent setup files.
	SkipAgents bool
	// ReinitLocal and DiscardRemote (--reinit-local --discard-remote) let
	// bd init proceed over a config naming a sync remote without prompting.
	ReinitLocal   bool
	DiscardRemote bool
}

// InitDatabase runs bd init --server with opts.
func (b *Beads) InitDatabase(opts InitOptions) error {
	args := []string{"init"}
	if opts.Prefix != "" {
		args = append(args, "--prefix", opts.Prefix)
	}
	if opts.Database != "" {
		args = append(args, "--database", opts.Database)
	}
	args = append(args, "--server")
	if opts.ServerHost != "" {
		args = append(args, "--server-host", opts.ServerHost)
	}
	if opts.ServerPort != 0 {
		args = append(args, "--server-port", strconv.Itoa(opts.ServerPort))
	}
	if opts.Force {
		args = append(args, "--force")
	}
	if opts.SkipAgents {
		args = append(args, "--skip-agents")
	}
	if opts.ReinitLocal {
		args = append(args, "--reinit-local")
	}
	if opts.DiscardRemote {
		args = append(args, "--discard-remote")
	}
	if opts.DestroyToken != "" {
		args = append(args, "--destroy-token="+opts.DestroyToken)
	}
	_, err := b.run(args...)
	return err
}

// MigrateRepoID stamps the database with its repository fingerprint (bd
// migrate --update-repo-id). It is idempotent.
func (b *Beads) MigrateRepoID() error {
	_, err := b.run("migrate", "--update-repo-id")
	return err
}

// MolWispList returns the wisps bd mol wisp list reports, with their ID,
// title, status, type, priority and timestamps. bd 1.x wraps them in an object
// ({"count":..,"wisps":[...]}); a bare array, as older bd printed, is read
// too. On a tracker-backed rig the tracker store answers and bd does not run.
func (b *Beads) MolWispList() ([]*Issue, error) {
	store, err := b.trackerStore()
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.MolWispList()
	}
	out, err := b.run("mol", "wisp", "list", "--json")
	if err != nil {
		return nil, err
	}
	return parseMolWispList(out)
}

// wispRecord is one entry of bd mol wisp list: an issue whose type bd prints
// under "type" rather than the "issue_type" its list command uses.
type wispRecord struct {
	Issue
	Type string `json:"type"`
}

func parseMolWispList(out []byte) ([]*Issue, error) {
	out = bytes.TrimSpace(out)
	if len(out) == 0 {
		return nil, nil
	}
	var records []wispRecord
	if out[0] == '[' {
		if err := json.Unmarshal(out, &records); err != nil {
			return nil, fmt.Errorf("parsing bd mol wisp list: %w", err)
		}
	} else {
		var wrapper struct {
			Wisps []wispRecord `json:"wisps"`
		}
		if err := json.Unmarshal(out, &wrapper); err != nil {
			return nil, fmt.Errorf("parsing bd mol wisp list: %w", err)
		}
		records = wrapper.Wisps
	}
	wisps := make([]*Issue, 0, len(records))
	for i := range records {
		record := &records[i]
		record.Ephemeral = true
		// The two spellings name one field; issue_type wins when bd prints
		// both.
		if record.Issue.Type == "" {
			record.Issue.Type = record.Type
		}
		wisps = append(wisps, &record.Issue)
	}
	return wisps, nil
}

// WispGCCandidates returns the IDs bd mol wisp gc would delete for an age
// threshold, without deleting anything (--dry-run): open wisps idle longer
// than age that nothing blocks, hooks or pins, and their unprotected
// dependents. gastown deliberately has no method that runs the real gc: an
// open merge-request wisp queued past the threshold is a candidate too. On a
// tracker-backed rig the tracker store answers and bd does not run.
func (b *Beads) WispGCCandidates(age time.Duration) ([]string, error) {
	store, err := b.trackerStore()
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.WispGCCandidates(age)
	}
	out, err := b.run("mol", "wisp", "gc", "--dry-run", "--json", "--age", age.String())
	if err != nil {
		return nil, err
	}
	var res struct {
		CleanedIDs []string `json:"cleaned_ids"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &res); err != nil {
		return nil, fmt.Errorf("parsing bd mol wisp gc --dry-run: %w", err)
	}
	return res.CleanedIDs, nil
}
