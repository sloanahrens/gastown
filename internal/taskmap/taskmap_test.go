package taskmap

import (
	"slices"
	"strings"
	"testing"
)

func TestValidate(t *testing.T) {
	t.Parallel()

	placed := Entry{Path: "status", Group: "orient", Use: "Use this to see where the town stands."}
	tests := []struct {
		name    string
		entries []Entry
		paths   []string
		want    []string
	}{
		{
			name:    "clean",
			entries: []Entry{placed},
			paths:   []string{"status"},
		},
		{
			name:    "command with no entry",
			entries: []Entry{placed},
			paths:   []string{"status", "orphan"},
			want:    []string{`"orphan": no task map entry`},
		},
		{
			name:    "entry has unknown group",
			entries: []Entry{{Path: "status", Group: "nowhere", Use: "Use this to see where the town stands."}},
			paths:   []string{"status"},
			want:    []string{`"status": task map entry has unknown group "nowhere"`},
		},
		{
			name:    "entry has empty Use",
			entries: []Entry{{Path: "status", Group: "orient"}},
			paths:   []string{"status"},
			want:    []string{`"status": task map entry has an empty Use`},
		},
		{
			name:    "entry has multi-line Use",
			entries: []Entry{{Path: "status", Group: "orient", Use: "Use this to see where the town stands.\nRead it before you act."}},
			paths:   []string{"status"},
			want:    []string{`"status": task map entry Use spans more than one line`},
		},
		{
			name:    "entry names no command",
			entries: []Entry{placed},
			want:    []string{`"status": task map entry names no command`},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			reg := NewRegistry()
			reg.Register(tc.entries...)
			got := reg.Validate(tc.paths)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("Validate(%v) = %q, want %q", tc.paths, got, tc.want)
			}
		})
	}
}

// TestRegistryQueries drives the registry the placement files fill, on a map
// this test owns: the default map grows with every placement bead, so an
// assertion that counts its entries would break as the map fills.
func TestRegistryQueries(t *testing.T) {
	t.Parallel()

	reg := NewRegistry()
	reg.Register(
		Entry{Path: "pool set", Group: "seats", Use: "Use this to move a seat."},
		Entry{Path: "pool list", Group: "seats", Use: "Use this to see the seats."},
		Entry{Path: "status", Group: "orient", Use: "Use this to see where the town stands."},
	)

	if e, ok := reg.Lookup("pool set"); !ok || e.Group != "seats" {
		t.Errorf("Lookup(pool set) = %+v, %v; want the registered entry", e, ok)
	}
	if _, ok := reg.Lookup("missing"); ok {
		t.Error("Lookup(missing) found an entry")
	}
	if got := reg.ByGroup("seats"); len(got) != 2 || got[0].Path != "pool list" || got[1].Path != "pool set" {
		t.Errorf("ByGroup(seats) = %+v; want both seats entries sorted by path", got)
	}
	if got := reg.Search("POOL"); len(got) != 2 || got[0].Path != "pool list" || got[1].Path != "pool set" {
		t.Errorf("Search(POOL) = %+v; want both pool entries sorted by path", got)
	}
	if got := reg.Search("move a seat"); len(got) != 1 || got[0].Path != "pool set" {
		t.Errorf("Search(move a seat) = %+v; want only the entry whose Use matches", got)
	}
}

// TestPackageFunctions drives the package-level entry points the placement
// files and callers use, so deleting a delegation turns it red. It asserts
// membership, never counts: the default map is shared with the placement
// files' inits, so a count here would break as the map fills.
//
//testpolicy:allow parallel — registers into the shared default map, which no other test may read mid-run
func TestPackageFunctions(t *testing.T) {
	entry := Entry{Path: "zz-wiring-alpha", Group: "orient", Use: "Use this to prove registration reaches the default map."}
	Register(entry)

	if got, ok := Lookup(entry.Path); !ok || got != entry {
		t.Errorf("Lookup(%s) = %+v, %v; want the registered entry", entry.Path, got, ok)
	}
	if got := ByGroup(entry.Group); !slices.Contains(got, entry) {
		t.Errorf("ByGroup(%s) = %+v; want the registered entry", entry.Group, got)
	}
	if got := Search(entry.Path); !slices.Contains(got, entry) {
		t.Errorf("Search(%s) = %+v; want the registered entry", entry.Path, got)
	}
	// A registered entry names a command the caller did not pass, so at least
	// this entry must be reported however many placement beads have landed.
	if problems := Validate(nil); len(problems) == 0 {
		t.Error("Validate(nil) reported no problem; want the registered entry flagged as naming no command")
	}
}

func TestGroups(t *testing.T) {
	t.Parallel()

	want := []Group{"orient", "dispatch", "land", "review", "roll", "seats", "sandboxes", "birds", "host", "dolt", "cost", "shutdown", "internal"}
	got := Groups()
	if !slices.Equal(got, want) {
		t.Fatalf("Groups() = %v, want %v", got, want)
	}
	got[0] = "mutated"
	if Groups()[0] != "orient" {
		t.Error("Groups() shares its slice with the caller")
	}
	for _, g := range want {
		d := Describe(g)
		if !strings.HasPrefix(d, "Use this ") || strings.Contains(d, "\n") {
			t.Errorf("Describe(%s) = %q; want one line starting \"Use this \"", g, d)
		}
	}
	if d := Describe("nowhere"); d != "" {
		t.Errorf("Describe(nowhere) = %q; want empty", d)
	}
}

// TestHandRunMetricsCommandsSitWithMetrics pins the metrics pipeline steps to
// host, beside the gt metrics entry: internal is gt's own plumbing, and a person
// starts these steps by hand (gt-c9tmkq).
func TestHandRunMetricsCommandsSitWithMetrics(t *testing.T) {
	t.Parallel()

	for _, path := range []string{
		"metrics all",
		"metrics analyse",
		"metrics extract",
		"metrics import-versions",
		"metrics run",
		"metrics snapshot",
		"metrics storypoints-adopt",
		"metrics storypoints-train",
	} {
		e, ok := Lookup(path)
		if !ok {
			t.Errorf("Lookup(%q) found no entry; the command needs a task map entry", path)
			continue
		}
		if e.Group != "host" {
			t.Errorf("Lookup(%q).Group = %q, want \"host\" beside gt metrics", path, e.Group)
		}
	}
}

// TestInternalHoldsNoMetricsCommands guards the same rule from the other side:
// no metrics command belongs in internal, so one added there later fails this
// test (gt-c9tmkq).
func TestInternalHoldsNoMetricsCommands(t *testing.T) {
	t.Parallel()

	for _, e := range ByGroup("internal") {
		if strings.HasPrefix(e.Path, "metrics") {
			t.Errorf("ByGroup(internal) holds %q; a metrics command is a tool a person runs, not gt plumbing", e.Path)
		}
	}
}

// TestSeatCycleUseNamesTheSituation pins the task map's rule for the cycle
// command (gt-qme1t2): a Use names the situation that calls for the command,
// so the tmux keybinding that usually invokes it is no part of the entry.
func TestSeatCycleUseNamesTheSituation(t *testing.T) {
	t.Parallel()

	e, ok := Lookup("cycle next")
	if !ok {
		t.Fatal(`Lookup("cycle next") found no entry`)
	}
	for _, binding := range []string{"C-b", "keybinding"} {
		if strings.Contains(e.Use, binding) {
			t.Errorf("cycle next Use = %q; it names a tmux keybinding (%q), not the situation that calls for the command", e.Use, binding)
		}
	}
}

// TestMailDeleteUseNamesTheSituation applies the same rule to mail delete
// (gt-jii0vu): "acknowledge" is the help's word for what the command does,
// so the Use names the situation instead.
func TestMailDeleteUseNamesTheSituation(t *testing.T) {
	t.Parallel()

	e, ok := Lookup("mail delete")
	if !ok {
		t.Fatal(`Lookup("mail delete") found no entry`)
	}
	if strings.Contains(e.Use, "acknowledge") {
		t.Errorf("mail delete Use = %q; it names the mechanism the help labels, not the situation that calls for the command", e.Use)
	}
}

// TestLandUseNamesTheSituation pins the task map's rule for the land parent
// (gt-ihezzz): a Use names the situation that sends a reader to the landing
// queue, not the menu of subcommands beneath it.
func TestLandUseNamesTheSituation(t *testing.T) {
	t.Parallel()

	e, ok := Lookup("land")
	if !ok {
		t.Fatal(`Lookup("land") found no entry`)
	}
	if !strings.HasPrefix(e.Use, "Use this when") {
		t.Errorf("land Use = %q; want a line starting \"Use this when\" that names the situation, not the subcommand menu", e.Use)
	}
}

// TestOmStatsUseNamesTheSituation applies the same rule to land om-stats
// (gt-ihezzz): the judgement it serves leads, and the breakdown by day, rig
// and agent follows it.
func TestOmStatsUseNamesTheSituation(t *testing.T) {
	t.Parallel()

	e, ok := Lookup("land om-stats")
	if !ok {
		t.Fatal(`Lookup("land om-stats") found no entry`)
	}
	if !strings.HasPrefix(e.Use, "Use this when") {
		t.Errorf("land om-stats Use = %q; want a line starting \"Use this when\" that names the situation, not the report's mechanism", e.Use)
	}
}

// TestPluginRecordRunUseNamesTheSituation applies the rule to plugin
// record-run (gt-h918sf): the Use names the situation and states the receipt
// plainly, rather than by the printing it stands in for.
func TestPluginRecordRunUseNamesTheSituation(t *testing.T) {
	t.Parallel()

	e, ok := Lookup("plugin record-run")
	if !ok {
		t.Fatal(`Lookup("plugin record-run") found no entry`)
	}
	if !strings.HasPrefix(e.Use, "Use this when") {
		t.Errorf("plugin record-run Use = %q; want a line starting \"Use this when\" that names the situation", e.Use)
	}
	if strings.Contains(e.Use, "receipt for printing") {
		t.Errorf("plugin record-run Use = %q; it names the receipt by the printing it stands in for, want the result the command records", e.Use)
	}
}

// TestFormulaSyncUseNamesTheSituation pins the opening place_p6c.go gives
// formula sync (gt-z6tm6a): the Use names the situation that sends a reader to
// the command, so it opens "Use this when" or "Use this to", not
// "Use this after".
func TestFormulaSyncUseNamesTheSituation(t *testing.T) {
	t.Parallel()

	e, ok := Lookup("formula sync")
	if !ok {
		t.Fatal(`Lookup("formula sync") found no entry`)
	}
	if !strings.HasPrefix(e.Use, "Use this when") && !strings.HasPrefix(e.Use, "Use this to") {
		t.Errorf("formula sync Use = %q; want a line starting \"Use this when\" or \"Use this to\" that names the situation", e.Use)
	}
}

// TestChannelAdminStaysInternal pins the grouping judgement place_p9a.go
// records (gt-jii0vu): channel create and delete administer a channel, which
// no task group describes, so a move needs that judgement revisited.
func TestChannelAdminStaysInternal(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"mail channel create", "mail channel delete"} {
		e, ok := Lookup(path)
		if !ok {
			t.Errorf("Lookup(%q) found no entry; the command needs a task map entry", path)
			continue
		}
		if e.Group != "internal" {
			t.Errorf("Lookup(%q).Group = %q, want \"internal\" per the recorded judgement", path, e.Group)
		}
	}
}

// TestConfigDaemonSetCheckPointsAtBackupName pins the rule for the config
// daemon entries (gt-xjidcc): the backup naming is stated once, in the
// config daemon entry, and the set Check points at it rather than restating it.
func TestConfigDaemonSetCheckPointsAtBackupName(t *testing.T) {
	t.Parallel()

	set, ok := Lookup("config daemon set")
	if !ok {
		t.Fatal(`Lookup("config daemon set") found no entry`)
	}
	if strings.Contains(set.Check, "config.json.bak-") {
		t.Errorf("config daemon set Check = %q; it restates the backup naming, want a pointer to the config daemon entry", set.Check)
	}
	if _, ok := Lookup("config daemon"); !ok {
		t.Error(`Lookup("config daemon") found no entry; the set Check points at it and needs it to exist`)
	}
}

// TestTownDeployerRequestCheckNamesTheSign pins the line place_town_deployer.go
// gives town deployer request (gt-z82llg, om finding 2abe307dca93): the Check
// gives the sign the step worked and leaves the request's refusal rules to the
// command's own help, so it states none of them again.
func TestTownDeployerRequestCheckNamesTheSign(t *testing.T) {
	t.Parallel()

	e, ok := Lookup("town deployer request")
	if !ok {
		t.Fatal(`Lookup("town deployer request") found no entry`)
	}
	for _, rule := range []string{"plan, apply or rollback", "plan directory name", "already in the inbox", "inside a pod"} {
		if strings.Contains(e.Check, rule) {
			t.Errorf("town deployer request Check = %q; it restates the rule %q, want the sign the step worked", e.Check, rule)
		}
	}
	for _, sign := range []string{"<inbox>/<id>.json", "inbox schema"} {
		if !strings.Contains(e.Check, sign) {
			t.Errorf("town deployer request Check = %q; it does not name the sign %q", e.Check, sign)
		}
	}
}

// TestSessionInjectUseOpensWhenPhrase pins the opening place_p5e.go gives
// session inject (gt-z96kdl): the Use names the situation and opens with the
// required phrase, "Use this when".
func TestSessionInjectUseOpensWhenPhrase(t *testing.T) {
	t.Parallel()

	e, ok := Lookup("session inject")
	if !ok {
		t.Fatal(`Lookup("session inject") found no entry`)
	}
	if !strings.HasPrefix(e.Use, "Use this when") {
		t.Errorf("session inject Use = %q; want a line starting \"Use this when\" that names the situation", e.Use)
	}
}

// TestSessionInjectUseAddsNoRuleTheHelpLacks pins that the session inject Use
// (gt-z96kdl) states only what the command's help states: inject is for file
// or raw send-keys input and gt nudge sends messages. It adds no length rule.
func TestSessionInjectUseAddsNoRuleTheHelpLacks(t *testing.T) {
	t.Parallel()

	e, ok := Lookup("session inject")
	if !ok {
		t.Fatal(`Lookup("session inject") found no entry`)
	}
	for _, rule := range []string{"too long", "short"} {
		if strings.Contains(e.Use, rule) {
			t.Errorf("session inject Use = %q; it states the rule %q the help does not state", e.Use, rule)
		}
	}
}

// TestTownStateSeedUseNamesTheSituation pins the line place_p7f.go gives town
// state seed (gt-yqf0hm): the Use names the situation that calls for the seed,
// so the helper Pod that carries it out is no part of the entry.
func TestTownStateSeedUseNamesTheSituation(t *testing.T) {
	t.Parallel()

	e, ok := Lookup("town state seed")
	if !ok {
		t.Fatal(`Lookup("town state seed") found no entry`)
	}
	if !strings.HasPrefix(e.Use, "Use this when") {
		t.Errorf("town state seed Use = %q; want a line starting \"Use this when\" that names the situation", e.Use)
	}
	for _, mechanism := range []string{"Pod", "helper"} {
		if strings.Contains(e.Use, mechanism) {
			t.Errorf("town state seed Use = %q; it names the mechanism %q, not the situation that calls for the command", e.Use, mechanism)
		}
	}
}

// TestPolecatStopCheckUseNamesTheSituation pins the line place_p10bd.go gives
// tap polecat-stop-check (gt-05hlvr): the Use names the situation that fires
// the check, so the Stop hook and the gt done call it carries out are no part
// of the entry.
func TestPolecatStopCheckUseNamesTheSituation(t *testing.T) {
	t.Parallel()

	e, ok := Lookup("tap polecat-stop-check")
	if !ok {
		t.Fatal(`Lookup("tap polecat-stop-check") found no entry`)
	}
	if !strings.HasPrefix(e.Use, "Use this when") {
		t.Errorf("tap polecat-stop-check Use = %q; want a line starting \"Use this when\" that names the situation", e.Use)
	}
	for _, mechanism := range []string{"Stop hook", "gt done"} {
		if strings.Contains(e.Use, mechanism) {
			t.Errorf("tap polecat-stop-check Use = %q; it names the mechanism %q, not the situation that calls for the command", e.Use, mechanism)
		}
	}
}

// TestChecksReadThroughGtBead pins that no registered Check starts with
// "bd show": bead reads go through gt bead show (gt-g3msoo).
func TestChecksReadThroughGtBead(t *testing.T) {
	t.Parallel()

	if e, ok := Lookup("bead close"); !ok || e.Check != "gt bead show <id>" {
		t.Fatalf("Lookup(bead close) = %+v, %v; want Check gt bead show <id>", e, ok)
	}
	for _, g := range Groups() {
		for _, e := range ByGroup(g) {
			if strings.HasPrefix(e.Check, "bd show") {
				t.Errorf("task map entry %q Check = %q; bead reads go through gt bead show", e.Path, e.Check)
			}
		}
	}
}
