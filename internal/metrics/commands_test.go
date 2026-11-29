package metrics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/land"
)

// The cases below drive the command layer through Main and Run, with the town
// wiring, the mango lookup and the filesystem answered from fixtures: no case
// reads ~/gt, starts a process, or writes outside its temp directory.

const commandToday = "2026-10-23"

// commandExtract is the fixture town's extract: two gastown landings in one
// week, one of them by hand, a shaped bead whose notes hold a rejection, a
// usage file and an overrun stop. Every landing's diff is cached, so the
// extract's size columns come from the fixture and no git runs. The town's
// gate-runs log is read from town, which has none.
func commandExtract(t *testing.T, town, outDir string) ExtractEnv {
	t.Helper()
	return ExtractEnv{
		LedgerLines: map[string][]string{"gastown": {
			extractLedgerLine(t, "gt-a", "gastown", "daemon", "2026-10-14T00:00:00Z"),
			extractLedgerLine(t, "gt-b", "gastown", "overseer-manual", "2026-10-14T00:00:00Z"),
		}},
		// No review lines: the fixture's rejection history comes from the
		// bead's notes.
		ReviewLines: []string{},
		Diffs:       commandDiffs(),
		RunBd:       extractBd(&[]bdCall{}),
		BeadDirs:    []string{"/g"},
		PrefixToRig: map[string]string{"gt": "gastown"},
		UsageFiles: map[string]UsageFile{"gt-a": {
			Models:   map[string]UsageModel{"m": {Calls: 1}},
			Sessions: []json.RawMessage{json.RawMessage(`{}`)},
		}},
		OverrunStates: map[string]OverrunState{
			"gt-a": {},
			"gt-b": {StopBeganAt: "2026-10-14T00:00:00Z"},
		},
		OMCommits: map[string][]OMCommit{"gastown": {
			{At: "2026-09-01T00:00:00Z", Text: `{"threshold": 0.7}`},
		}},
		OutDir:   outDir,
		Today:    commandToday,
		JevLog:   jevLogFile(t),
		TownRoot: town,
	}
}

// commandDiffs is the fixture's diff source: each landing's commit is cached,
// so Stats answers without a runner and the cache has something to save.
func commandDiffs() *GitDiffSource {
	cache := DiffCache{}
	for _, bead := range []string{"gt-a", "gt-b"} {
		cache[DiffKey{Rig: "gastown", Commit: "c-" + bead}] = DiffStat{LinesAdded: 5, LinesDeleted: 5, FilesTouched: 1}
	}
	return &GitDiffSource{Cache: cache}
}

// commandTown is one fixture run: the wired town, the file seams the steps
// after the extract read through, and the buffer the receipts go to.
type commandTown struct {
	real      RealTown
	env       Env
	out       *bytes.Buffer
	wireCalls int
}

// newCommandTown wires the fixture: a temp town and docs directory, with the
// extract writing under the town's runtime as the real wiring has it.
func newCommandTown(t *testing.T) *commandTown {
	t.Helper()
	town, docs := t.TempDir(), t.TempDir()
	return &commandTown{
		real: RealTown{
			Town:    town,
			DocsDir: docs,
			Extract: commandExtract(t, town, filepath.Join(town, ".runtime", "metrics", commandToday)),
		},
		env: Env{Town: town, ReadFile: os.ReadFile, ReadDir: listDir},
		out: &bytes.Buffer{},
	}
}

// outDir is the extract's output directory.
func (f *commandTown) outDir() string { return f.real.Extract.OutDir }

// commands is the fixture as one invocation: every step wired to it and no
// mango binary, which is a host without mango.
func (f *commandTown) commands() Commands {
	return Commands{
		Today: commandToday,
		Wire: func(context.Context) (RealTown, error) {
			f.wireCalls++
			return f.real, nil
		},
		Env:   f.env,
		Mango: func(string) string { return "" },
		Out:   f.out,
	}
}

// run is Main over the fixture's invocation.
func (f *commandTown) run(t *testing.T, argv ...string) (int, error) {
	t.Helper()
	return Main(context.Background(), argv, f.commands())
}

// readFile reads path and fails the case when it cannot.
func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// requireFile fails the case unless path exists.
func requireFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

// TestMetricsMainUsage holds Main's answer to an argv that is not one command:
// the usage line, rc 2, and no town read.
func TestMetricsMainUsage(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		argv []string
	}{
		{"no arguments", nil},
		{"an unknown command", []string{"frobnicate"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			wired := false
			code, err := Main(context.Background(), tc.argv, Commands{
				Wire: func(context.Context) (RealTown, error) {
					wired = true
					return RealTown{}, errors.New("the wiring must not run")
				},
				Out: &out,
			})
			if err != nil {
				t.Fatalf("Main: %v", err)
			}
			if code != 2 {
				t.Errorf("code = %d, want 2", code)
			}
			if got, want := out.String(), usageText+"\n"; got != want {
				t.Errorf("out = %q, want %q", got, want)
			}
			if wired {
				t.Error("the town was wired for an argv that names no command")
			}
		})
	}
}

// TestMetricsRunRefusesAnUnknownCommand holds Run to refusing a name Main would
// never pass it, rather than running nothing and reporting success.
func TestMetricsRunRefusesAnUnknownCommand(t *testing.T) {
	t.Parallel()
	wired := false
	err := Run(context.Background(), "frobnicate", Commands{
		Wire: func(context.Context) (RealTown, error) {
			wired = true
			return RealTown{}, nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "frobnicate") {
		t.Fatalf("err = %v, want a refusal naming the command", err)
	}
	if wired {
		t.Error("the town was wired for a name that is not a subcommand")
	}
}

// TestMetricsWireReadsTheTownTheWiringBuilt holds the steps after the extract to
// the town the wiring returned, even when the caller's Env names another, so a
// caller that supplies only file seams still reads the town the extract read.
func TestMetricsWireReadsTheTownTheWiringBuilt(t *testing.T) {
	t.Parallel()
	readFile := func(string) ([]byte, error) { return nil, errors.New("not read") }
	c := Commands{
		Wire: func(context.Context) (RealTown, error) { return RealTown{Town: "/wired"}, nil },
		Env:  Env{Town: "/stale", ReadFile: readFile},
	}
	real, env, err := c.wire(context.Background())
	if err != nil {
		t.Fatalf("wire: %v", err)
	}
	if real.Town != "/wired" || env.Town != "/wired" {
		t.Errorf("towns = %q, %q, want the wired %q", real.Town, env.Town, "/wired")
	}
	if env.ReadFile == nil {
		t.Error("wire dropped the caller's file seam")
	}
}

// TestMetricsExtract drives the extract command: the four tables and the footer
// are written into the wired town, both caches are saved, and the receipt
// counts the landings and the weekly rows.
func TestMetricsExtract(t *testing.T) {
	t.Parallel()
	town := newCommandTown(t)
	code, err := town.run(t, CommandExtract)
	if err != nil {
		t.Fatalf("Main: %v", err)
	}
	if code != 0 {
		t.Errorf("code = %d, want 0", code)
	}
	want := fmt.Sprintf("extract: 2 landings, 2 weekly rows -> %s\n", town.outDir())
	if got := town.out.String(); got != want {
		t.Errorf("out = %q, want %q", got, want)
	}
	for _, name := range []string{"landings.csv", "landings.sidecar.json", "weekly.csv", "beads.csv", "footer.json"} {
		requireFile(t, filepath.Join(town.outDir(), name))
	}
	for _, name := range []string{"handoff_bytes.json", "diffstats.json"} {
		requireFile(t, filepath.Join(town.real.Town, ".runtime", "metrics", "cache", name))
	}
}

// TestMetricsReport drives the report command over an earlier extract's output:
// the digest is written under the docs directory and its path is the receipt.
func TestMetricsReport(t *testing.T) {
	t.Parallel()
	town := newCommandTown(t)
	if _, err := town.run(t, CommandExtract); err != nil {
		t.Fatalf("extract: %v", err)
	}
	town.out.Reset()
	code, err := town.run(t, CommandReport)
	if err != nil {
		t.Fatalf("Main: %v", err)
	}
	if code != 0 {
		t.Errorf("code = %d, want 0", code)
	}
	path := filepath.Join(town.real.DocsDir, commandToday+"-town-metrics.md")
	if got, want := town.out.String(), "report: "+path+"\n"; got != want {
		t.Errorf("out = %q, want %q", got, want)
	}
	text := readFile(t, path)
	if !strings.HasPrefix(text, "# Town metrics "+commandToday+"\n") {
		t.Errorf("digest starts %q, want its dated heading", firstLine(text))
	}
}

// TestMetricsBacktest drives the backtest command: the section is written into
// the extract's output directory, carries the unconfirmed regime event, and the
// report embeds it.
func TestMetricsBacktest(t *testing.T) {
	t.Parallel()
	town := newCommandTown(t)
	if _, err := town.run(t, CommandExtract); err != nil {
		t.Fatalf("extract: %v", err)
	}
	writeTownFile(t, filepath.Join(town.real.DocsDir, "regime-events.json"),
		`[{"date": "2026-10-14", "what": "gate raised", "confirmed": false}]`)
	town.out.Reset()
	if _, err := town.run(t, CommandBacktest); err != nil {
		t.Fatalf("Main: %v", err)
	}
	if got, want := town.out.String(), "backtest: section written\n"; got != want {
		t.Errorf("out = %q, want %q", got, want)
	}
	section := readFile(t, filepath.Join(town.outDir(), reportBacktestName))
	for _, wantText := range []string{"| rework depth |", "gate raised [unconfirmed]"} {
		if !strings.Contains(section, wantText) {
			t.Errorf("section = %q, want it to hold %q", section, wantText)
		}
	}
	town.out.Reset()
	if _, err := town.run(t, CommandReport); err != nil {
		t.Fatalf("report: %v", err)
	}
	digest := readFile(t, filepath.Join(town.real.DocsDir, commandToday+"-town-metrics.md"))
	if !strings.Contains(digest, "## Usefulness backtest\n\nEvents (from") {
		t.Error("digest does not embed the backtest section")
	}
}

// TestMetricsMango drives the mango command over a town whose review log and
// merging split the section's tables read: the section is written beside the
// tables and the receipt says it was.
func TestMetricsMango(t *testing.T) {
	t.Parallel()
	town := newCommandTown(t)
	writeTownFile(t, land.TownReviewsFile(town.real.Town).Path, firstPassLine(t, firstPassVerdict("gt-a", 1, land.VerdictApprove)))
	writeTownFile(t, commandLandingLog(t, town.real.Town), firstPassLine(t, firstPassLanded("gt-a", firstPassAt)))
	mango, _ := mangoSectionRun(t, mangoSectionResult)
	cmds := town.commands()
	cmds.Mango = func(string) string { return "/opt/mango" }
	cmds.Env.Run = mango
	cmds.Env.Beads = firstPassStores(t, map[string]string{"gt-a": "polecat/alfa/gt-a"}, nil)
	if _, err := town.run(t, CommandExtract); err != nil {
		t.Fatalf("extract: %v", err)
	}
	town.out.Reset()
	if err := Run(context.Background(), CommandMango, cmds); err != nil {
		t.Fatalf("Main: %v", err)
	}
	if got, want := town.out.String(), "mango: section written\n"; got != want {
		t.Errorf("out = %q, want %q", got, want)
	}
	text := readFile(t, filepath.Join(town.outDir(), reportMangoName))
	if !strings.HasPrefix(text, "### Weekly table profile\n") {
		t.Errorf("section starts %q, want the weekly table profile", firstLine(text))
	}
	for _, name := range []string{"mango-summary.json"} {
		requireFile(t, filepath.Join(town.outDir(), name))
	}
}

// TestMetricsMangoWithoutABinary drives the host that has no mango: the section
// still says where the tables are, and the receipt is that first line rather
// than "section written".
func TestMetricsMangoWithoutABinary(t *testing.T) {
	t.Parallel()
	town := newCommandTown(t)
	if _, err := town.run(t, CommandExtract); err != nil {
		t.Fatalf("extract: %v", err)
	}
	town.out.Reset()
	if _, err := town.run(t, CommandMango); err != nil {
		t.Fatalf("Main: %v", err)
	}
	want := fmt.Sprintf("mango: mango binary not found; CSVs written to %s, mango step skipped.\n", town.outDir())
	if got := town.out.String(); got != want {
		t.Errorf("out = %q, want %q", got, want)
	}
	if text := readFile(t, filepath.Join(town.outDir(), reportMangoName)); !strings.HasPrefix(text, "mango binary not found;") {
		t.Errorf("section starts %q, want the missing-binary line", firstLine(text))
	}
}

// TestMetricsAll drives all: the four steps run in order over one wiring, and
// the digest it writes embeds both sections.
func TestMetricsAll(t *testing.T) {
	t.Parallel()
	town := newCommandTown(t)
	code, err := town.run(t, CommandAll)
	if err != nil {
		t.Fatalf("Main: %v", err)
	}
	if code != 0 {
		t.Errorf("code = %d, want 0", code)
	}
	lines := strings.Split(strings.TrimSuffix(town.out.String(), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("receipts = %q, want four lines", lines)
	}
	wants := []string{
		fmt.Sprintf("extract: 2 landings, 2 weekly rows -> %s", town.outDir()),
		fmt.Sprintf("mango: mango binary not found; CSVs written to %s, mango step skipped.", town.outDir()),
		"backtest: section written",
		"report: " + filepath.Join(town.real.DocsDir, commandToday+"-town-metrics.md"),
	}
	for i, want := range wants {
		if lines[i] != want {
			t.Errorf("receipt %d = %q, want %q", i, lines[i], want)
		}
	}
	if town.wireCalls != 1 {
		t.Errorf("the town was wired %d times, want once", town.wireCalls)
	}
	digest := readFile(t, filepath.Join(town.real.DocsDir, commandToday+"-town-metrics.md"))
	if !strings.Contains(digest, "## Mango findings\n\nmango binary not found;") {
		t.Error("digest does not embed the mango section")
	}
	if !strings.Contains(digest, "## Usefulness backtest\n\n") {
		t.Error("digest does not embed the backtest section")
	}
}

// TestMetricsStepsNeedTheDaysExtract holds the three steps after the extract to
// failing on an output directory no extract wrote, rather than reporting a
// section written from nothing.
func TestMetricsStepsNeedTheDaysExtract(t *testing.T) {
	t.Parallel()
	for _, command := range []string{CommandMango, CommandBacktest, CommandReport} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			town := newCommandTown(t)
			cmds := town.commands()
			cmds.Mango = func(string) string { return "/opt/mango" }
			err := Run(context.Background(), command, cmds)
			if err == nil {
				t.Fatalf("%s over an empty output directory succeeded", command)
			}
			if !strings.HasPrefix(err.Error(), command+": ") {
				t.Errorf("err = %v, want it to name %s", err, command)
			}
			if town.out.Len() != 0 {
				t.Errorf("receipts = %q, want none from a step that failed", town.out.String())
			}
		})
	}
}

// TestMetricsExtractNamesTheStepThatFailed drives each way the extract command
// stops: a wiring that failed, an extract with a source it cannot read, and
// caches that cannot be saved.
func TestMetricsExtractNamesTheStepThatFailed(t *testing.T) {
	t.Parallel()
	wireErr := errors.New("the town is not reachable")
	fileAsTown := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(fileAsTown, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name      string
		overrides commandOverrides
		want      string
	}{
		{"wiring", commandOverrides{wireErr: wireErr}, "the town is not reachable"},
		{"extract", commandOverrides{noDiffs: true}, "Diffs is unset"},
		{"save caches", commandOverrides{town: fileAsTown}, "save caches"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			code, err := Main(context.Background(), []string{CommandExtract}, tc.overrides.invocation(t, &buf))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to hold %q", err, tc.want)
			}
			if code != 1 {
				t.Errorf("code = %d, want 1 with the error returned", code)
			}
			if buf.Len() != 0 {
				t.Errorf("receipts = %q, want none from a run that failed", buf.String())
			}
		})
	}
}

// commandOverrides is the fixture overrides a failing extract case runs with.
type commandOverrides struct {
	wireErr error
	noDiffs bool
	town    string
}

// invocation is the fixture's invocation with the case's overrides applied.
func (s commandOverrides) invocation(t *testing.T, out *bytes.Buffer) Commands {
	t.Helper()
	town := newCommandTown(t)
	real := town.real
	if s.noDiffs {
		real.Extract.Diffs = nil
	}
	if s.town != "" {
		real.Town = s.town
	}
	return Commands{
		Today: commandToday,
		Wire: func(context.Context) (RealTown, error) {
			if s.wireErr != nil {
				return RealTown{}, s.wireErr
			}
			return real, nil
		},
		Env: town.env,
		Out: out,
	}
}

// TestFindMango holds the lookup's order: the override as given, then the
// platform's build, then the legacy build, then PATH, and nothing when none of
// them runs here. The lookup is pinned to linux/arm64 so no case reads the host.
func TestFindMango(t *testing.T) {
	t.Parallel()
	const town = "/town"
	const linux = "linux"
	platform := filepath.Join(town, ".runtime", "metrics", "bin", "linux-arm64", "mango")
	legacy := filepath.Join(town, ".runtime", "metrics", "bin", "mango")
	elf := []byte("\x7fELF\x02\x01\x01")
	macho := []byte{0xcf, 0xfa, 0xed, 0xfe, 0x07, 0x00}
	text := []byte("not a binary\n")
	// present lists the paths Exists answers true for.
	present := func(paths ...string) func(string) bool {
		return func(path string) bool {
			for _, p := range paths {
				if path == p {
					return true
				}
			}
			return false
		}
	}
	// heads answers ReadHead from a map of path to header; a path not in it is
	// unreadable.
	heads := func(m map[string][]byte) func(string) ([]byte, error) {
		return func(path string) ([]byte, error) {
			if head, ok := m[path]; ok {
				return head, nil
			}
			return nil, errors.New("unreadable")
		}
	}
	noPath := func(string) (string, error) { return "", errors.New("not found") }
	// wrongExists and wrongPath answer a case that consults them where it
	// returns something other than its expected path, so a lookup that asks
	// first fails the case.
	wrongExists := func(string) bool { return true }
	wrongPath := func(string) (string, error) { return "/wrong/mango", nil }
	cases := []struct {
		name   string
		goos   string
		lookup MangoLookup
		want   string
	}{
		{
			"MANGO_BIN is taken as given",
			linux,
			MangoLookup{
				Getenv:   func(string) string { return "/opt/mango" },
				Exists:   wrongExists,
				LookPath: wrongPath,
			},
			"/opt/mango",
		},
		{
			"the platform binary is next",
			linux,
			MangoLookup{
				Getenv:   func(string) string { return "" },
				Exists:   present(platform),
				LookPath: wrongPath,
			},
			platform,
		},
		{
			"the platform binary wins over a legacy bin/mango of this OS",
			linux,
			MangoLookup{
				Getenv:   func(string) string { return "" },
				Exists:   present(platform, legacy),
				LookPath: wrongPath,
				ReadHead: heads(map[string][]byte{legacy: elf}),
			},
			platform,
		},
		{
			"a legacy file with the other OS's header is not returned",
			linux,
			MangoLookup{
				Getenv:   func(string) string { return "" },
				Exists:   present(legacy),
				LookPath: noPath,
				ReadHead: heads(map[string][]byte{legacy: macho}),
			},
			"",
		},
		{
			"a legacy file with the host OS's header is returned",
			linux,
			MangoLookup{
				Getenv:   func(string) string { return "" },
				Exists:   present(legacy),
				LookPath: wrongPath,
				ReadHead: heads(map[string][]byte{legacy: elf}),
			},
			legacy,
		},
		{
			"an ELF legacy file is not returned on darwin",
			"darwin",
			MangoLookup{
				Getenv:   func(string) string { return "" },
				Exists:   present(legacy),
				LookPath: noPath,
				ReadHead: heads(map[string][]byte{legacy: elf}),
			},
			"",
		},
		{
			"a legacy file in no known format is returned",
			linux,
			MangoLookup{
				Getenv:   func(string) string { return "" },
				Exists:   present(legacy),
				LookPath: wrongPath,
				ReadHead: heads(map[string][]byte{legacy: text}),
			},
			legacy,
		},
		{
			"a legacy file whose header cannot be read is skipped, so PATH is asked",
			linux,
			MangoLookup{
				Getenv:   func(string) string { return "" },
				Exists:   present(legacy),
				LookPath: func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
				ReadHead: heads(map[string][]byte{"/usr/local/bin/mango": elf}),
			},
			"/usr/local/bin/mango",
		},
		{
			"a PATH hit with the other OS's header is skipped",
			linux,
			MangoLookup{
				Getenv:   func(string) string { return "" },
				Exists:   present(),
				LookPath: func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
				ReadHead: heads(map[string][]byte{"/usr/local/bin/mango": macho}),
			},
			"",
		},
		{
			"a PATH hit with the host OS's header is returned",
			linux,
			MangoLookup{
				Getenv:   func(string) string { return "" },
				Exists:   present(),
				LookPath: func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
				ReadHead: heads(map[string][]byte{"/usr/local/bin/mango": elf}),
			},
			"/usr/local/bin/mango",
		},
		{
			"a PATH hit whose header cannot be read is not returned",
			linux,
			MangoLookup{
				Getenv:   func(string) string { return "" },
				Exists:   present(),
				LookPath: func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
				ReadHead: heads(nil),
			},
			"",
		},
		{
			"no binary at all",
			linux,
			MangoLookup{
				Getenv:   func(string) string { return "" },
				Exists:   present(),
				LookPath: noPath,
			},
			"",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lookup := tc.lookup
			lookup.GOOS, lookup.GOARCH = tc.goos, "arm64"
			if got := FindMango(town, lookup); got != tc.want {
				t.Errorf("FindMango = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestFindMangoReadsTheHeaderOfTheFileItFinds runs the lookup's own header read
// over a legacy file in a temp town: a Mac binary is skipped, a file of this OS
// is returned, a legacy path whose header cannot be read is skipped, and no
// PATH is asked when the legacy file answers.
func TestFindMangoReadsTheHeaderOfTheFileItFinds(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	legacy := filepath.Join(town, ".runtime", "metrics", "bin", "mango")
	writeTownFile(t, legacy, "\xcf\xfa\xed\xfe\x07\x00\x00\x01")
	noPath := func(string) (string, error) { return "", errors.New("not found") }
	lookup := MangoLookup{
		Getenv:   func(string) string { return "" },
		Exists:   hostExists,
		LookPath: noPath,
		GOOS:     "linux",
		GOARCH:   "arm64",
	}
	if got := FindMango(town, lookup); got != "" {
		t.Errorf("FindMango over a Mach-O legacy file = %q, want none", got)
	}
	writeTownFile(t, legacy, "\x7fELF\x02\x01\x01\x00")
	if got := FindMango(town, lookup); got != legacy {
		t.Errorf("FindMango over an ELF legacy file = %q, want %q", got, legacy)
	}
	// A directory at the legacy path exists, so Exists answers true, but its
	// header cannot be read: the lookup skips it rather than returning a path
	// the host cannot run.
	dirTown := t.TempDir()
	legacyDir := filepath.Join(dirTown, ".runtime", "metrics", "bin", "mango")
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", legacyDir, err)
	}
	if got := FindMango(dirTown, lookup); got != "" {
		t.Errorf("FindMango over a legacy path with no readable header = %q, want none", got)
	}
}

// TestHostReadHead holds the header read to its four bytes: a longer file
// yields its first four, a shorter file what it holds, and a file that cannot
// be opened or read is an error rather than an empty header.
func TestHostReadHead(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	tests := []struct {
		name    string
		content string
		missing bool
		dir     bool
		want    string
		wantErr bool
	}{
		{"a longer file yields its first four bytes", "\x7fELF\x02\x01", false, false, "\x7fELF", false},
		{"a shorter file yields what it holds", "ab", false, false, "ab", false},
		{"an empty file yields no bytes", "", false, false, "", false},
		{"a missing file is an error", "", true, false, "", true},
		{"a directory opens but cannot be read, which is an error", "", false, true, "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(town, strings.ReplaceAll(tc.name, " ", "-"))
			switch {
			case tc.dir:
				if err := os.MkdirAll(path, 0o755); err != nil {
					t.Fatal(err)
				}
			case !tc.missing:
				writeTownFile(t, path, tc.content)
			}
			got, err := hostReadHead(path)
			if (err != nil) != tc.wantErr {
				t.Fatalf("hostReadHead error = %v, want error %v", err, tc.wantErr)
			}
			if string(got) != tc.want {
				t.Errorf("hostReadHead = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestBacktestRowsCarryTheWeeksFiguresAndCounts holds the typed weekly rows to
// the backtest's rows: a figure and a count the week has are carried, a figure
// it lacks is absent, and the labels are not values.
func TestBacktestRowsCarryTheWeeksFiguresAndCounts(t *testing.T) {
	t.Parallel()
	size := 12.5
	rows := backtestRows([]WeeklyMetrics{{
		Week: "2026-10-19", Rig: "ALL", Landings: 7, SizeMedian: &size,
	}})
	if len(rows) != 1 {
		t.Fatalf("rows = %v, want one", rows)
	}
	row := rows[0]
	if row.Week != "2026-10-19" || row.Rig != "ALL" {
		t.Errorf("row = %+v, want the week and rig carried", row)
	}
	if got := row.Values["landings"]; got != 7 {
		t.Errorf("landings = %v, want the week's count", got)
	}
	if got := row.Values["size_median"]; got != size {
		t.Errorf("size_median = %v, want %v", got, size)
	}
	if _, ok := row.Values["size_p90"]; ok {
		t.Error("size_p90 is carried for a week that has none, want it absent")
	}
	if _, ok := row.Values["dominant_model"]; ok {
		t.Error("dominant_model is carried as a value, want the labels left out")
	}
}

// failingWriter is an Out whose writes fail, as a closed pipe's do.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("closed pipe") }

// TestMetricsReportsAFailedReceipt holds a run to failing when its receipt
// could not be written, rather than counting a run nobody saw as a success.
func TestMetricsReportsAFailedReceipt(t *testing.T) {
	t.Parallel()
	town := newCommandTown(t)
	cmds := town.commands()
	cmds.Out = failingWriter{}
	code, err := Main(context.Background(), []string{CommandExtract}, cmds)
	if err == nil || !strings.Contains(err.Error(), "closed pipe") {
		t.Fatalf("err = %v, want the failed receipt's error", err)
	}
	if code != 1 {
		t.Errorf("code = %d, want 1 with the error returned", code)
	}
}

// TestMetricsSectionWriteNamesTheFileItCannotWrite drives a section that cannot
// be written: the error names the file rather than leaving the step silent.
func TestMetricsSectionWriteNamesTheFileItCannotWrite(t *testing.T) {
	t.Parallel()
	notADirectory := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADirectory, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := writeText(notADirectory, reportBacktestName, "section")
	if err == nil || !strings.Contains(err.Error(), reportBacktestName+": ") {
		t.Fatalf("err = %v, want it to open with %s's name", err, reportBacktestName)
	}
}

// TestWriteBacktestTreatsAMissingOrCorruptSummaryAsNoTargets holds the backtest
// to reading a summary that is absent or half-written as naming no target, so
// the box column stays unanswered rather than reading a file's partial contents
// as a failed replication.
func TestWriteBacktestTreatsAMissingOrCorruptSummaryAsNoTargets(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, summary string
	}{
		{"missing", ""},
		// The first entry decodes before the second one's type fails, so a
		// reader that kept what it decoded would name a target here.
		{"corrupt", `{"rejected_before_landing": {"boxes": 2, "holdout_positives": 3}, "bad": "not a target"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := newCommandTown(t)
			if _, err := town.run(t, CommandExtract); err != nil {
				t.Fatalf("extract: %v", err)
			}
			if tc.summary != "" {
				writeTownFile(t, filepath.Join(town.outDir(), mangoSummaryName), tc.summary)
			}
			text, err := WriteBacktest(town.env, town.outDir(), town.real.DocsDir)
			if err != nil {
				t.Fatalf("WriteBacktest: %v", err)
			}
			cells := reworkDepthCells(t, text)
			if cells[0] != "n/a" {
				t.Errorf("mango box replicates = %q, want n/a for a summary that names no target", cells[0])
			}
			if cells[1] != BacktestUndecided {
				t.Errorf("verdict = %q, want %q", cells[1], BacktestUndecided)
			}
		})
	}
}

// reworkDepthCells is the mango box column and the verdict of the backtest
// table's rework-depth row.
func reworkDepthCells(t *testing.T, section string) []string {
	t.Helper()
	for _, line := range strings.Split(section, "\n") {
		if !strings.HasPrefix(line, "| rework depth |") {
			continue
		}
		fields := strings.Split(line, "|")
		if len(fields) < 7 {
			t.Fatalf("row %q has %d cells", line, len(fields))
		}
		return []string{strings.TrimSpace(fields[4]), strings.TrimSpace(fields[6])}
	}
	t.Fatalf("the section has no rework depth row:\n%s", section)
	return nil
}

// TestWriteMangoSectionReportsASectionItCannotWrite drives the write the mango
// command makes after the section renders: a section that cannot be written is
// an error naming the file, not a receipt for a file nobody wrote.
func TestWriteMangoSectionReportsASectionItCannotWrite(t *testing.T) {
	t.Parallel()
	outDir := t.TempDir()
	// A non-empty directory under the section's name: the atomic write's
	// rename cannot replace it, whatever the directory's mode.
	if err := os.MkdirAll(filepath.Join(outDir, reportMangoName, "kept"), 0o755); err != nil {
		t.Fatal(err)
	}
	// No binary means the section needs no file of the extract's to render, so
	// the write is the step that fails.
	_, err := WriteMangoSection(context.Background(), Env{}, outDir, "", MangoSectionOptions{})
	if err == nil || !strings.Contains(err.Error(), reportMangoName+": ") {
		t.Fatalf("err = %v, want it to open with %s's name", err, reportMangoName)
	}
}

// TestWriteBacktestReportsEachFailure drives the backtest command's three ways
// of stopping: a seam it was not given, a weekly row it cannot date, and a
// section it cannot write.
func TestWriteBacktestReportsEachFailure(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		env  Env
		// prepare writes the case's output directory; it is given the extract
		// the fixture wrote.
		prepare func(t *testing.T, town *commandTown)
		want    string
	}{
		{
			"no file seam",
			Env{},
			nil,
			"write backtest: Env.ReadFile is unset",
		},
		{
			"a weekly row it cannot date",
			Env{ReadFile: os.ReadFile},
			func(t *testing.T, town *commandTown) {
				writeTownFile(t, filepath.Join(town.outDir(), weeklyName), "week,rig,thin,dominant_model,size_median\n"+
					"2026-10-19,ALL,False,,12.5\nnot-a-date,ALL,False,,13\n")
			},
			"not-a-date",
		},
		{
			"a section it cannot write",
			Env{ReadFile: os.ReadFile},
			func(t *testing.T, town *commandTown) {
				if err := os.MkdirAll(filepath.Join(town.outDir(), reportBacktestName, "kept"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
			reportBacktestName + ": ",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := newCommandTown(t)
			if _, err := town.run(t, CommandExtract); err != nil {
				t.Fatalf("extract: %v", err)
			}
			if tc.prepare != nil {
				tc.prepare(t, town)
			}
			_, err := WriteBacktest(tc.env, town.outDir(), town.real.DocsDir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to hold %q", err, tc.want)
			}
		})
	}
}

// TestRecordStoryPointsWeeklyFailed: the record of a run that spent the week is
// the time and the error's first line, written beside the stamp through the
// weekly store seam; a store that cannot write returns its error instead of the
// failure going unrecorded silently.
func TestRecordStoryPointsWeeklyFailed(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 5, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		err  error
		// layOut prepares the stamp's directory when the row drives the
		// directory's own refusal; it returns the stamp path to use.
		layOut func(t *testing.T, stampPath string) string
		// store replaces the in-memory store when the row drives its refusal.
		store func(dir, name string, write func(io.Writer) error) error
		// want is the content the row writes; empty when the row refuses.
		want    string
		wantErr string
	}{
		{
			name: "an error naming adoptions.jsonl is recorded with the time",
			err:  errors.New("read the adoptions log adoptions.jsonl: permission denied"),
			want: "2026-11-29T05:00:00Z\nread the adoptions log adoptions.jsonl: permission denied\n",
		},
		{
			name: "a multi-line error keeps only its first line",
			err:  errors.New("the retrain failed\nbuilt 0 rows from 3"),
			want: "2026-11-29T05:00:00Z\nthe retrain failed\n",
		},
		{
			name: "a store that cannot write returns its error",
			err:  errors.New("the extract cannot be dated"),
			store: func(string, string, func(io.Writer) error) error {
				return errors.New("no space left on device")
			},
			wantErr: "no space left on device",
		},
		{
			name: "the failure has nowhere to be recorded",
			err:  errors.New("the extract cannot be dated"),
			layOut: func(t *testing.T, stampPath string) string {
				// A file where the story-points directory goes: the record's
				// directory cannot be made.
				if err := os.WriteFile(filepath.Dir(stampPath), nil, 0o644); err != nil {
					t.Fatalf("lay out a file in place of the story-points directory: %v", err)
				}
				return stampPath
			},
			wantErr: "create",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stampPath := filepath.Join(t.TempDir(), "storypoints", storyPointsWeeklyStampName)
			path := stampPath
			if tc.layOut != nil {
				path = tc.layOut(t, stampPath)
			}
			var gotDir, gotName string
			var got strings.Builder
			c := Commands{storyPointsStore: storyPointsStore{Write: func(dir, name string, write func(io.Writer) error) error {
				gotDir, gotName = dir, name
				return write(&got)
			}}}
			if tc.store != nil {
				c.storyPointsStore.Write = tc.store
			}
			err := c.recordStoryPointsWeeklyFailed(path, now, tc.err)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want it to name %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("recordStoryPointsWeeklyFailed: %v", err)
			}
			if want := filepath.Dir(stampPath); gotDir != want || gotName != storyPointsWeeklyFailedName {
				t.Errorf("wrote %s/%s, want %s/%s", gotDir, gotName, want, storyPointsWeeklyFailedName)
			}
			if got.String() != tc.want {
				t.Errorf("content = %q, want %q", got.String(), tc.want)
			}
		})
	}
}

// memoryWeeklyStore is the weekly run's store seam, writing into a map instead
// of the host; a name in refuse fails its write instead.
type memoryWeeklyStore struct {
	writes map[string]string
	refuse map[string]error
}

func (s *memoryWeeklyStore) Write(dir, name string, write func(io.Writer) error) error {
	if err := s.refuse[name]; err != nil {
		return err
	}
	var buf strings.Builder
	if err := write(&buf); err != nil {
		return err
	}
	if s.writes == nil {
		s.writes = map[string]string{}
	}
	s.writes[filepath.Join(dir, name)] = buf.String()
	return nil
}

// refuseAdoptions lays out an adoptions log that cannot be read.
func refuseAdoptions(t *testing.T, fix trainTestFixture) {
	t.Helper()
	if err := os.MkdirAll(storyPointsAdoptionsPath(fix.town), 0o755); err != nil {
		t.Fatalf("lay out adoptions.jsonl as a directory: %v", err)
	}
}

// TestStoryPointsWeeklyFailureRecordsTheSpentWeek: weeklyFailure writes the
// failure beside the stamp once the week is spent, so a spent week is read back
// with the step that spent it. A retryable failure writes nothing; a failure
// file that cannot be written is joined to the error, line and week unchanged (gt-7hqtcf).
func TestStoryPointsWeeklyFailureRecordsTheSpentWeek(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		prepare  func(t *testing.T, fix trainTestFixture) // the failure met; the default is the embedder
		refuse   map[string]error                         // the store write that fails
		spent    bool                                     // the week is recorded
		recorded bool                                     // weekly.failed is written
		wantErr  []string
	}{
		{
			name:     "an unreadable adoptions log is recorded with the time",
			prepare:  refuseAdoptions,
			spent:    true,
			recorded: true,
			wantErr:  []string{"adoptions.jsonl"},
		},
		{
			name:    "a retryable failure writes nothing",
			wantErr: []string{"embedder unreachable"},
		},
		{
			name:    "a failure file that cannot be written is joined to the error",
			prepare: refuseAdoptions,
			refuse:  map[string]error{storyPointsWeeklyFailedName: errors.New("no space left on device")},
			spent:   true,
			wantErr: []string{"adoptions.jsonl", "no space left on device"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fix := newTrainTestFixture(t, trainTestBeads(90, 1, true))
			writeWeeklyLastRun(t, fix.town, weeklyNow.Add(-8*24*time.Hour))
			if tc.prepare != nil {
				tc.prepare(t, fix)
			}
			store := &memoryWeeklyStore{refuse: tc.refuse}
			var out strings.Builder
			c := weeklyCommands(t, fix, &out, weeklyNow, weeklyBase(t), trainTestEmbedder{fail: !tc.spent})
			c.storyPointsStore.Write = store.Write
			err := c.RunStoryPointsWeekly(context.Background())
			for _, want := range tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("err = %v, want it to name %q", err, want)
				}
			}
			stampPath := storyPointsWeeklyStampPath(fix.town)
			failedPath := filepath.Join(filepath.Dir(stampPath), storyPointsWeeklyFailedName)
			if tc.spent {
				if got, want := store.writes[stampPath], weeklyNow.Format(time.RFC3339)+"\n"; got != want {
					t.Errorf("weekly.stamp = %q, want the week spent at %q", got, want)
				}
				if !strings.Contains(out.String(), "the week is spent") {
					t.Errorf("out = %q, want the line saying the week is spent", out.String())
				}
			}
			content, ok := store.writes[failedPath]
			if ok != tc.recorded {
				t.Fatalf("weekly.failed = %q, written = %v, want %v", content, ok, tc.recorded)
			}
			first, rest, _ := strings.Cut(content, "\n")
			line, _, _ := strings.Cut(rest, "\n")
			if tc.recorded && (first != weeklyNow.Format(time.RFC3339) || !strings.Contains(line, "adoptions.jsonl")) {
				t.Errorf("weekly.failed = %q, want the time %s and a line naming adoptions.jsonl", content, weeklyNow.Format(time.RFC3339))
			}
			if !tc.spent && len(store.writes) != 0 {
				t.Errorf("writes = %v, want a retryable failure to write nothing", store.writes)
			}
		})
	}
}

// TestStoryPointsWeeklyRunRecordsItsFailure: a run that completes with a decision
// removes the weekly.failed an earlier spent week left, and a run with none left
// succeeds. A weekly.failed that cannot be written is joined to the failure that
// spent the week, and one that cannot be removed is returned with the week
// spent (gt-2qlgse).
func TestStoryPointsWeeklyRunRecordsItsFailure(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		failed  func(t *testing.T, failedPath string)    // lays out weekly.failed before the run; nil leaves none
		spendBy func(t *testing.T, fix trainTestFixture) // the step that fails the run; nil completes it
		refuse  map[string]error                         // the store write that fails
		wantErr []string                                 // what the returned error names; nil for none
	}{
		{
			name: "a completed run after a failure removes weekly.failed",
			failed: func(t *testing.T, failedPath string) {
				writeAt(t, failedPath, weeklyNow.Add(-8*24*time.Hour).Format(time.RFC3339)+"\nembedder unreachable\n")
			},
		},
		{
			name: "a completed run with no weekly.failed succeeds",
		},
		{
			name:    "a failed weekly.failed write is joined to the failure",
			spendBy: refuseAdoptions,
			refuse:  map[string]error{storyPointsWeeklyFailedName: errors.New("no space left on device")},
			wantErr: []string{"adoptions.jsonl", "weekly.failed", "no space left on device"},
		},
		{
			name: "a weekly.failed that cannot be removed is returned with the week spent",
			failed: func(t *testing.T, failedPath string) {
				// A directory holding a file cannot be removed, so the clear fails.
				writeAt(t, filepath.Join(failedPath, "held"), "held\n")
			},
			wantErr: []string{"weekly.failed", "could not be cleared", "the week is spent"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fix := newTrainTestFixture(t, trainTestBeads(90, 1, true))
			writeWeeklyLastRun(t, fix.town, weeklyNow.Add(-8*24*time.Hour))
			failedPath := filepath.Join(filepath.Dir(storyPointsWeeklyStampPath(fix.town)), storyPointsWeeklyFailedName)
			if tc.failed != nil {
				tc.failed(t, failedPath)
			}
			if tc.spendBy != nil {
				tc.spendBy(t, fix)
			}
			var out strings.Builder
			c := weeklyCommands(t, fix, &out, weeklyNow, weeklyBase(t), trainTestEmbedder{})
			c.StoryPointsAutoAdopt = true
			if tc.refuse != nil {
				c.storyPointsStore.Write = (&memoryWeeklyStore{refuse: tc.refuse}).Write
			}
			err := c.RunStoryPointsWeekly(context.Background())
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("RunStoryPointsWeekly: %v", err)
				}
				if _, serr := os.Stat(failedPath); !errors.Is(serr, os.ErrNotExist) {
					t.Errorf("weekly.failed is still there after a completed run (stat err = %v)", serr)
				}
				return
			}
			for _, want := range tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("err = %v, want it to name %q", err, want)
				}
			}
		})
	}
}

// firstPassLine is rec as one log line, which is what the review and landing
// logs carry.
func firstPassLine(t *testing.T, rec any) string {
	t.Helper()
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal %T: %v", rec, err)
	}
	return string(data) + "\n"
}

// commandLandingLog is the path of rig gastown's landing log in town.
func commandLandingLog(t *testing.T, town string) string {
	t.Helper()
	file, err := land.RigLandingsFile(town, "gastown")
	if err != nil {
		t.Fatalf("landing log: %v", err)
	}
	return file.Path
}
