package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// fakeDirSource is a town's addressable beads and seats; a nil field fails
// that listing the way bd does in a town with no database.
type fakeDirSource struct {
	seats    []string
	groups   map[string]*beads.GroupFields
	queues   map[string]*beads.Issue
	channels map[string]*beads.ChannelFields
}

var errNoDatabase = errors.New("no beads database found")

func (f fakeDirSource) ListSeatNames() ([]string, error) {
	if f.seats == nil {
		return nil, errNoDatabase
	}
	return f.seats, nil
}

func (f fakeDirSource) ListGroupBeads() (map[string]*beads.GroupFields, error) {
	if f.groups == nil {
		return nil, errNoDatabase
	}
	return f.groups, nil
}

func (f fakeDirSource) ListQueueBeads() (map[string]*beads.Issue, error) {
	if f.queues == nil {
		return nil, errNoDatabase
	}
	return f.queues, nil
}

func (f fakeDirSource) ListChannelBeads() (map[string]*beads.ChannelFields, error) {
	if f.channels == nil {
		return nil, errNoDatabase
	}
	return f.channels, nil
}

func mailDirectoryJSON(t *testing.T, src mailDirectorySource) mailDirectoryReport {
	t.Helper()
	var out bytes.Buffer
	if err := writeMailDirectory(&out, io.Discard, src, true); err != nil {
		t.Fatalf("writeMailDirectory: %v", err)
	}
	var report mailDirectoryReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("unmarshal JSON output: %v\nraw output:\n%s", err, out.String())
	}
	return report
}

// TestRunMailDirectory_WellKnownAddresses: with no beads database every
// listing warns, and the addresses that actually resolve are still listed
// in the table. @town, @crew and @witnesses have no agent registry to expand
// them and are not listed (gt-2czgm, gt-5goimt).
func TestRunMailDirectory_WellKnownAddresses(t *testing.T) {
	t.Parallel()
	var out, warn bytes.Buffer
	if err := writeMailDirectory(&out, &warn, fakeDirSource{}, false); err != nil {
		t.Fatalf("writeMailDirectory: %v", err)
	}
	output := out.String()
	for _, addr := range []string{"--self", "@overseer", "ADDRESS", "TYPE", "(4 warnings)"} {
		if !strings.Contains(output, addr) {
			t.Errorf("output lacks %q:\n%s", addr, output)
		}
	}
	for _, addr := range []string{"@town", "@crew", "@witnesses"} {
		if strings.Contains(output, addr) {
			t.Errorf("output lists %q, which is refused or has no agent registry:\n%s", addr, output)
		}
	}
	// gt mail send has no --human flag, so the directory must not offer it.
	if strings.Contains(output, "--human") {
		t.Errorf("output still lists --human:\n%s", output)
	}
	if strings.Count(warn.String(), "warning:") != 4 {
		t.Errorf("warnings:\n%s", warn.String())
	}
}

// TestRunMailDirectory_JSONCarriesWarnings: --json carries the same listing
// warnings text mode writes to stderr, so a caller that never sees stderr can
// still tell a partial listing from a complete one (gt-2czgm).
func TestRunMailDirectory_JSONCarriesWarnings(t *testing.T) {
	t.Parallel()
	report := mailDirectoryJSON(t, fakeDirSource{})
	if len(report.Warnings) != 4 {
		t.Errorf("warnings = %v; want one per failed listing", report.Warnings)
	}
	for _, w := range report.Warnings {
		if !strings.Contains(w, "could not list") {
			t.Errorf("warning %q does not name a listing failure", w)
		}
	}
	// A town whose listings all succeed still encodes warnings as [], not null.
	report = mailDirectoryJSON(t, fakeDirSource{
		seats:    []string{},
		groups:   map[string]*beads.GroupFields{},
		queues:   map[string]*beads.Issue{},
		channels: map[string]*beads.ChannelFields{},
	})
	if report.Warnings == nil || len(report.Warnings) != 0 {
		t.Errorf("warnings = %v, want an empty list", report.Warnings)
	}
}

// TestRunMailDirectory_JSONOutput lists every kind of address as JSON.
func TestRunMailDirectory_JSONOutput(t *testing.T) {
	t.Parallel()
	report := mailDirectoryJSON(t, fakeDirSource{
		seats:    []string{"gastown/witness"},
		groups:   map[string]*beads.GroupFields{"ops": {}},
		queues:   map[string]*beads.Issue{"hq-q1": {Description: "name: work"}, "hq-q2": {Description: ""}},
		channels: map[string]*beads.ChannelFields{"alerts": {}},
	})
	got := map[string]string{}
	for _, e := range report.Addresses {
		got[e.Address] = e.Type
	}
	for addr, typ := range map[string]string{"gastown/witness": "agent", "group:ops": "group", "queue:work": "queue", "channel:alerts": "channel", "@overseer": "special"} {
		if got[addr] != typ {
			t.Errorf("address %q has type %q, want %q (all: %v)", addr, got[addr], typ, got)
		}
	}
	if _, ok := got["@town"]; ok {
		t.Error("@town listed, but there is no agent registry to expand it")
	}
	if _, ok := got["queue:"]; ok {
		t.Error("a queue with no name field was listed")
	}
	if _, ok := got["--human"]; ok {
		t.Error("--human listed, but gt mail send rejects it")
	}
}

// TestRunMailDirectory_Deduplication: every address is listed once, however
// many sources name it. Two queue beads declaring the same name are the
// duplicate the writer has to collapse.
func TestRunMailDirectory_Deduplication(t *testing.T) {
	t.Parallel()
	report := mailDirectoryJSON(t, fakeDirSource{
		queues: map[string]*beads.Issue{
			"hq-q1": {Description: "name: work"},
			"hq-q2": {Description: "name: work"},
		},
	})
	seen := map[string]int{}
	for _, e := range report.Addresses {
		seen[e.Address]++
	}
	if seen["queue:work"] != 1 {
		t.Errorf("queue:work listed %d times, want 1", seen["queue:work"])
	}
	for addr, n := range seen {
		if n > 1 {
			t.Errorf("address %q appears %d times", addr, n)
		}
	}
}

// TestRunMailDirectory_SortOrder: entries sort by type, then address.
func TestRunMailDirectory_SortOrder(t *testing.T) {
	t.Parallel()
	report := mailDirectoryJSON(t, fakeDirSource{
		seats:  []string{"gastown/witness", "alpha/witness"},
		groups: map[string]*beads.GroupFields{"zeta": {}, "alpha": {}},
	})
	for i := 1; i < len(report.Addresses); i++ {
		prev, curr := report.Addresses[i-1], report.Addresses[i]
		if prev.Type > curr.Type || (prev.Type == curr.Type && prev.Address > curr.Address) {
			t.Errorf("%q (%s) sorts before %q (%s)", prev.Address, prev.Type, curr.Address, curr.Type)
		}
	}
}

// fakeListClient answers every bead listing with no beads.
type fakeListClient struct{ beads.Client }

func (fakeListClient) List(beads.ListOptions) ([]*beads.Issue, error) { return nil, nil }

// TestAgentBeadRetireSeatRecords: the directory lists the seats the intent
// records name at both levels, and warns when they cannot be read (gt-0mp1es).
func TestAgentBeadRetireSeatRecords(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		records []string
		file    bool
		agents  string
		warns   int
	}{
		{"records name seats at both levels", []string{"gastown/polecats.slit.json", "beads/witness.json", "deacon.json"}, false, "beads/witness,deacon,gastown/polecats/slit", 0},
		{"absent agents directory is no seats", nil, false, "", 0},
		{"unreadable agents path warns", nil, true, "", 1},
	} {
		townRoot := t.TempDir()
		base := filepath.Join(townRoot, ".runtime", "agents")
		if tt.file {
			if err := os.WriteFile(filepath.Join(townRoot, ".runtime"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for _, rel := range tt.records {
			path := filepath.Join(base, rel)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		report := mailDirectoryJSON(t, townDirBeads{b: fakeListClient{}, townRoot: townRoot})
		var agents []string
		for _, e := range report.Addresses {
			if e.Type == "agent" {
				agents = append(agents, e.Address)
			}
		}
		if got := strings.Join(agents, ","); got != tt.agents {
			t.Errorf("%s: agents = %q, want %q", tt.name, got, tt.agents)
		}
		if len(report.Warnings) != tt.warns || (tt.warns > 0 && !strings.Contains(report.Warnings[0], "could not list agents")) {
			t.Errorf("%s: warnings = %v, want %d naming the failed seat listing", tt.name, report.Warnings, tt.warns)
		}
	}
}

func TestDirectoryEntry_JSONTags(t *testing.T) {
	t.Parallel()
	e := DirectoryEntry{Address: "gastown/witness", Type: "agent"}
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var raw map[string]string
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if raw["address"] != "gastown/witness" {
		t.Errorf("JSON key should be 'address', got: %v", raw)
	}
	if raw["type"] != "agent" {
		t.Errorf("JSON key should be 'type', got: %v", raw)
	}
}
