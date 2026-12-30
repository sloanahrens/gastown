package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/polecat"
)

// doltRespawnCounted builds one bead's entry as polecat.RespawnCounts reports
// it: at the limit once its count has reached it.
func doltRespawnCounted(bead string, count, limit int) polecat.RespawnCount {
	return polecat.RespawnCount{Bead: bead, Count: count, Limit: limit, AtLimit: count >= limit}
}

// doltRespawnRoutes writes the town's routes file.
func doltRespawnRoutes(t *testing.T, town, routes string) {
	t.Helper()
	p := filepath.Join(town, ".beads", beads.RoutesFileName)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(routes), 0o644); err != nil {
		t.Fatal(err)
	}
}

// doltRespawnTown writes a town whose respawn state tracks the given counts, so
// the registered read runs polecat.RespawnCounts over a fixture rather than
// the live town.
func doltRespawnTown(t *testing.T, counts map[string]int) string {
	t.Helper()
	town := t.TempDir()
	beads := make(map[string]any, len(counts))
	for bead, count := range counts {
		beads[bead] = map[string]any{"bead_id": bead, "count": count}
	}
	data, err := json.Marshal(map[string]any{"beads": beads})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(town, constants.DirRuntime, "bead-respawn-counts.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return town
}

// Two beads at the limit and one a count under draw two rows in the at-limit
// group and one in the one-under group, each with its count and the limit.
func TestDoltRespawnSectionSplitsTheGroups(t *testing.T) {
	t.Parallel()

	section := doltRespawnSection([]polecat.RespawnCount{
		doltRespawnCounted("gt-a", 3, 3),
		doltRespawnCounted("gt-b", 3, 3),
		doltRespawnCounted("gt-c", 2, 3),
	})
	if got, want := section.Title, "Beads at the respawn limit"; got != want {
		t.Errorf("Title = %q, want %q", got, want)
	}
	if want := []string{"group", "bead", "count", "limit"}; !reflect.DeepEqual(section.Head, want) {
		t.Errorf("Head = %q, want %q", section.Head, want)
	}
	want := [][]string{
		{"at limit", "gt-a", "3", "3"},
		{"at limit", "gt-b", "3", "3"},
		{"one under", "gt-c", "2", "3"},
	}
	if !reflect.DeepEqual(section.Rows, want) {
		t.Errorf("Rows = %q, want %q", section.Rows, want)
	}
}

// Fourteen beads at the limit list the first ten and say "+4 more" on their own
// row; the four past the tenth are not listed.
func TestDoltRespawnSectionCapsAtTen(t *testing.T) {
	t.Parallel()

	counts := make([]polecat.RespawnCount, 0, 14)
	for i := 1; i <= 14; i++ {
		counts = append(counts, doltRespawnCounted(fmt.Sprintf("gt-%02d", i), 3, 3))
	}

	section := doltRespawnSection(counts)
	if len(section.Rows) != 11 {
		t.Fatalf("Rows = %q, want the ten beads and the +4 more line", section.Rows)
	}
	for i := 1; i <= 10; i++ {
		want := []string{"at limit", fmt.Sprintf("gt-%02d", i), "3", "3"}
		if got := section.Rows[i-1]; !reflect.DeepEqual(got, want) {
			t.Errorf("row %d = %q, want %q", i, got, want)
		}
	}
	if want := []string{"at limit", "+4 more", "", ""}; !reflect.DeepEqual(section.Rows[10], want) {
		t.Errorf("the summary row = %q, want %q", section.Rows[10], want)
	}
	for _, row := range section.Rows {
		if row[1] == "gt-11" || row[1] == "gt-12" || row[1] == "gt-13" || row[1] == "gt-14" {
			t.Errorf("the section lists %q past the tenth bead", row[1])
		}
	}
}

// More one-under beads than doltRespawnShown list the newest by LastRespawn,
// which here is reverse bead id order, then one "+4 more" row.
func TestDoltRespawnCapsOneUnderNewestFirst(t *testing.T) {
	t.Parallel()

	n := doltRespawnShown + 4
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	counts := make([]polecat.RespawnCount, 0, n)
	for i := 1; i <= n; i++ {
		c := doltRespawnCounted(fmt.Sprintf("gt-under-%02d", i), 2, 3)
		c.LastRespawn = base.Add(time.Duration(i) * time.Hour)
		counts = append(counts, c)
	}
	section := doltRespawnSection(counts)
	if len(section.Rows) != doltRespawnShown+1 {
		t.Fatalf("Rows = %q, want %d beads and a +4 more row", section.Rows, doltRespawnShown)
	}
	for i := 0; i < doltRespawnShown; i++ {
		if got, want := section.Rows[i][1], fmt.Sprintf("gt-under-%02d", n-i); got != want {
			t.Errorf("row %d = %q, want %q (newest first)", i, got, want)
		}
	}
	wantMore := []string{"one under", "+4 more", "", ""}
	if !reflect.DeepEqual(section.Rows[doltRespawnShown], wantMore) {
		t.Errorf("the summary row = %q, want %q", section.Rows[doltRespawnShown], wantMore)
	}
}

// Tied LastRespawn times list the one-under beads in bead id order.
func TestDoltRespawnSectionTiesOneUnderByBeadID(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var counts []polecat.RespawnCount
	for _, bead := range []string{"gt-c", "gt-a", "gt-b"} {
		c := doltRespawnCounted(bead, 2, 3)
		c.LastRespawn = at
		counts = append(counts, c)
	}
	section := doltRespawnSection(counts)
	want := [][]string{
		{"one under", "gt-a", "2", "3"},
		{"one under", "gt-b", "2", "3"},
		{"one under", "gt-c", "2", "3"},
	}
	if !reflect.DeepEqual(section.Rows, want) {
		t.Errorf("Rows = %q, want %q", section.Rows, want)
	}
}

// RespawnCounts copies each record's LastRespawn and keeps its count-then-id
// order, so the section can sort the one-under group newest first.
func TestDoltRespawnCountsCarryLastRespawn(t *testing.T) {
	t.Parallel()

	town := t.TempDir()
	path := filepath.Join(town, constants.DirRuntime, "bead-respawn-counts.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	state := `{"beads":{` +
		`"gt-b":{"bead_id":"gt-b","count":2,"last_respawn":"2026-12-01T02:00:00Z"},` +
		`"gt-a":{"bead_id":"gt-a","count":2,"last_respawn":"2026-12-01T01:00:00Z"}}}`
	if err := os.WriteFile(path, []byte(state), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := polecat.RespawnCounts(town)
	if err != nil {
		t.Fatalf("RespawnCounts: %v", err)
	}
	limit := config.DefaultRecoveryMaxBeadRespawns
	want := []polecat.RespawnCount{
		{Bead: "gt-a", Count: 2, Limit: limit, LastRespawn: time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)},
		{Bead: "gt-b", Count: 2, Limit: limit, LastRespawn: time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("RespawnCounts = %+v, want %+v", got, want)
	}
}

// A limit of zero leaves no bead one count under it: a state holding a negative
// count would otherwise draw as "one under" a limit nothing can be under.
func TestDoltRespawnSectionHasNoOneUnderGroupBelowOne(t *testing.T) {
	t.Parallel()

	section := doltRespawnSection([]polecat.RespawnCount{
		doltRespawnCounted("gt-at", 0, 0),
		{Bead: "gt-corrupt", Count: -1, Limit: 0},
	})
	want := [][]string{{"at limit", "gt-at", "0", "0"}}
	if !reflect.DeepEqual(section.Rows, want) {
		t.Errorf("Rows = %q, want %q", section.Rows, want)
	}
}

// A reader that cannot read the state fails the section with an Err and no
// rows: an empty table would read as no bead being at the limit.
func TestDoltRespawnSectionReaderErrorIsItsErr(t *testing.T) {
	t.Parallel()

	boom := fmt.Errorf("reading respawn state: truncated")
	read := func(ctx context.Context, _ time.Time) (dashboard.DoltSection, error) {
		return readDoltRespawnSection(ctx, func(string) ([]polecat.RespawnCount, error) {
			return nil, boom
		}, func(string, string, []string) ([]*beads.Issue, error) {
			t.Error("the read asked for closed beads after the counts failed")
			return nil, nil
		})
	}
	got := readDoltSection(doltSectionReader{key: "respawn", read: read}, t.TempDir(), time.Second, time.Now())
	if got.Err == "" {
		t.Fatalf("the failed read drew %+v, want an Err", got)
	}
	if !strings.Contains(got.Err, "truncated") {
		t.Errorf("Err = %q, want it to carry the reader's reason", got.Err)
	}
	if got.Head != nil || got.Rows != nil {
		t.Errorf("the failed section carries a table: Head=%q Rows=%q", got.Head, got.Rows)
	}
}

// The section is registered under `respawn`, refuses a context without a town
// root, and its registered read lists the fixture town's beads through
// polecat.RespawnCounts.
func TestDoltRespawnSectionIsRegistered(t *testing.T) {
	t.Parallel()

	var read doltSectionRead
	for _, r := range doltSections.snapshot() {
		if r.key == "respawn" {
			read = r.read
		}
	}
	if read == nil {
		t.Fatal("no section is registered under the key respawn")
	}
	if _, err := read(context.Background(), time.Now()); err == nil || !strings.Contains(err.Error(), "town root") {
		t.Errorf("the registered read with no town root answered %v, want a refusal naming the missing root", err)
	}

	town := doltRespawnTown(t, map[string]int{})
	section, err := read(withDoltTownRoot(context.Background(), town), time.Now())
	if err != nil {
		t.Fatalf("the registered respawn read: %v", err)
	}
	if section.Key != "" {
		t.Errorf("the read filled its own key %q; the registration owns it", section.Key)
	}
	if section.Title != "Beads at the respawn limit" {
		t.Errorf("Title = %q, want Beads at the respawn limit", section.Title)
	}
	if !strings.Contains(section.Note, "closed beads are dropped in every store") {
		t.Errorf("Note = %q, want it to say closed beads are dropped in every store", section.Note)
	}
	if len(section.Rows) != 0 {
		t.Errorf("Rows = %q, want none for a town with no counted beads", section.Rows)
	}
}

// Closed beads are dropped before the section draws: a closed bead is in
// neither group nor the "+N more" count, an open one stays, the reader is asked
// about the sorted ids at the limit or one under, and a failed read adds an
// "unreadable" row naming the store rather than failing the section.
func TestDoltRespawnDropsClosedBeads(t *testing.T) {
	t.Parallel()

	town := doltDispatchTown(t, "gastown")
	doltRespawnRoutes(t, town, `{"prefix":"hq-","path":"."}`+"\n"+`{"prefix":"gt-","path":"gastown/mayor/rig"}`+"\n")
	counts := make([]polecat.RespawnCount, 0, 15)
	for i := 1; i <= 12; i++ {
		counts = append(counts, doltRespawnCounted(fmt.Sprintf("gt-%02d", i), 3, 3))
	}
	counts = append(counts,
		doltRespawnCounted("hq-01", 3, 3),
		doltRespawnCounted("gt-closed-under", 2, 3),
		doltRespawnCounted("gt-open-under", 2, 3),
		doltRespawnCounted("gt-far", 1, 3),
	)
	readCounts := func(string) ([]polecat.RespawnCount, error) { return counts, nil }
	askedIDs := []string{}
	closed := func(_, _ string, ids []string) ([]*beads.Issue, error) {
		askedIDs = append(askedIDs, ids...)
		return []*beads.Issue{{ID: "hq-01"}, {ID: "gt-03"}, {ID: "gt-closed-under"}}, nil
	}
	section, err := readDoltRespawnSection(withDoltTownRoot(context.Background(), town), readCounts, closed)
	if err != nil {
		t.Fatalf("readDoltRespawnSection: %v", err)
	}
	wantIDs := []string{
		"hq-01", "gt-01", "gt-02", "gt-03", "gt-04", "gt-05", "gt-06",
		"gt-07", "gt-08", "gt-09", "gt-10", "gt-11", "gt-12",
		"gt-closed-under", "gt-open-under",
	}
	if !reflect.DeepEqual(askedIDs, wantIDs) {
		t.Errorf("the closed-bead reader asked about %q, want %q", askedIDs, wantIDs)
	}
	// Thirteen at limit less the closed gt-03 and hq-01 leaves eleven: ten rows and "+1 more".
	if len(section.Rows) != doltRespawnShown+2 {
		t.Fatalf("Rows = %q, want %d at-limit rows, a +1 more row and the open one-under row", section.Rows, doltRespawnShown)
	}
	for _, row := range section.Rows {
		if row[1] == "gt-03" || row[1] == "gt-closed-under" {
			t.Errorf("the section lists the closed bead %q in row %q", row[1], row)
		}
	}
	if want := []string{"at limit", "+1 more", "", ""}; !reflect.DeepEqual(section.Rows[doltRespawnShown], want) {
		t.Errorf("the at-limit summary row = %q, want %q", section.Rows[doltRespawnShown], want)
	}
	if want := []string{"one under", "gt-open-under", "2", "3"}; !reflect.DeepEqual(section.Rows[doltRespawnShown+1], want) {
		t.Errorf("the one-under row = %q, want %q", section.Rows[doltRespawnShown+1], want)
	}

	boom := errors.New("bd list: connection refused")
	read := func(ctx context.Context, _ time.Time) (dashboard.DoltSection, error) {
		return readDoltRespawnSection(ctx, readCounts, func(_, _ string, _ []string) ([]*beads.Issue, error) {
			return nil, boom
		})
	}
	got := readDoltSection(doltSectionReader{key: "respawn", read: read}, town, time.Second, time.Now())
	if got.Err != "" {
		t.Errorf("a failed closed-bead read drew Err %q, want none", got.Err)
	}
	for _, want := range [][]string{
		{"unreadable", "hq: " + boom.Error(), "", ""},
		{"unreadable", "gastown: " + boom.Error(), "", ""},
	} {
		if !doltRespawnHasRow(got.Rows, want) {
			t.Errorf("Rows = %q, want a row %q naming the unreadable store", got.Rows, want)
		}
	}
}

// doltRespawnHasRow reports whether rows holds want.
func doltRespawnHasRow(rows [][]string, want []string) bool {
	for _, row := range rows {
		if reflect.DeepEqual(row, want) {
			return true
		}
	}
	return false
}

// A town with no bead at the limit or one under asks the closed-bead reader
// nothing.
func TestDoltRespawnAsksNothingWithoutCountedBeads(t *testing.T) {
	t.Parallel()

	section, err := readDoltRespawnSection(withDoltTownRoot(context.Background(), "/town"),
		func(string) ([]polecat.RespawnCount, error) {
			return []polecat.RespawnCount{doltRespawnCounted("gt-far", 1, 3)}, nil
		}, func(string, string, []string) ([]*beads.Issue, error) {
			t.Error("the closed-bead reader was asked when no bead was at the limit or one under")
			return nil, nil
		})
	if err != nil {
		t.Fatalf("readDoltRespawnSection: %v", err)
	}
	if len(section.Rows) != 0 {
		t.Errorf("Rows = %q, want none", section.Rows)
	}
}

// Closed beads of hq and every rig store drop; an unknown stays; unreadable
// store beta keeps its beads and gets an "unreadable" row; a failed registry
// read fails the section.
func TestDoltRespawnDropsClosedBeadsOfEveryStore(t *testing.T) {
	t.Parallel()
	town := doltDispatchTown(t, "alpha", "beta")
	doltRespawnRoutes(t, town, `{"prefix":"hq-","path":"."}`+"\n"+`{"prefix":"alpha-","path":"alpha/mayor/rig"}`+"\n"+`{"prefix":"beta-","path":"beta/mayor/rig"}`+"\n")
	counts := []polecat.RespawnCount{doltRespawnCounted("hq-1", 3, 3), doltRespawnCounted("alpha-1", 3, 3),
		doltRespawnCounted("beta-1", 3, 3), doltRespawnCounted("hq-open", 3, 3)}
	readCounts := func(string) ([]polecat.RespawnCount, error) { return counts, nil }
	closedBy := map[string][]string{"hq": {"hq-1"}, "alpha": {"alpha-1"}, "beta": {"beta-1"}}
	var asked []string
	closed := func(_, store string, _ []string) ([]*beads.Issue, error) {
		asked = append(asked, store)
		return doltDispatchIssues(closedBy[store]...), nil
	}
	section, err := readDoltRespawnSection(withDoltTownRoot(context.Background(), town), readCounts, closed)
	if err != nil {
		t.Fatalf("readDoltRespawnSection: %v", err)
	}
	if want := []string{"hq", "alpha", "beta"}; !reflect.DeepEqual(asked, want) {
		t.Errorf("the closed-bead reader walked %q, want %q", asked, want)
	}
	if want := [][]string{{"at limit", "hq-open", "3", "3"}}; !reflect.DeepEqual(section.Rows, want) {
		t.Errorf("Rows = %q, want only the unknown bead %q", section.Rows, want)
	}

	boom := errors.New("bd list: connection refused")
	failing := func(_, store string, _ []string) ([]*beads.Issue, error) {
		if store == "beta" {
			return nil, boom
		}
		return doltDispatchIssues(closedBy[store]...), nil
	}
	section, err = readDoltRespawnSection(withDoltTownRoot(context.Background(), town), readCounts, failing)
	if err != nil {
		t.Fatalf("readDoltRespawnSection with beta unreadable: %v", err)
	}
	want := [][]string{
		{"at limit", "beta-1", "3", "3"},
		{"at limit", "hq-open", "3", "3"},
		{"unreadable", "beta: " + boom.Error(), "", ""},
	}
	if !reflect.DeepEqual(section.Rows, want) {
		t.Errorf("Rows with beta unreadable = %q, want %q", section.Rows, want)
	}

	if _, err := readDoltRespawnSection(withDoltTownRoot(context.Background(), t.TempDir()), readCounts, closed); err == nil || !strings.Contains(err.Error(), "rig registry") {
		t.Errorf("a failed registry read answered %v, want a refusal naming the rig registry", err)
	}
}

// One store's failed closed-bead read leaves its beads in the section and adds
// an "unreadable" row naming the store and why; the other stores still drop
// their closed beads.
func TestDoltRespawnNamesAnUnreadableStore(t *testing.T) {
	t.Parallel()

	town := doltDispatchTown(t, "alpha", "beta")
	doltRespawnRoutes(t, town, `{"prefix":"hq-","path":"."}`+"\n"+`{"prefix":"alpha-","path":"alpha/mayor/rig"}`+"\n"+`{"prefix":"beta-","path":"beta/mayor/rig"}`+"\n")
	counts := []polecat.RespawnCount{
		doltRespawnCounted("alpha-open", 3, 3),
		doltRespawnCounted("beta-closed", 3, 3),
		doltRespawnCounted("hq-gamma", 3, 3),
	}
	readCounts := func(string) ([]polecat.RespawnCount, error) { return counts, nil }
	boom := errors.New("bd list: connection refused")
	closed := func(_, store string, _ []string) ([]*beads.Issue, error) {
		switch store {
		case "alpha":
			return nil, boom
		case "beta":
			return doltDispatchIssues("beta-closed"), nil
		default:
			return nil, nil
		}
	}
	section, err := readDoltRespawnSection(withDoltTownRoot(context.Background(), town), readCounts, closed)
	if err != nil {
		t.Fatalf("readDoltRespawnSection: %v", err)
	}
	want := [][]string{
		{"at limit", "alpha-open", "3", "3"},
		{"at limit", "hq-gamma", "3", "3"},
		{"unreadable", "alpha: " + boom.Error(), "", ""},
	}
	if !reflect.DeepEqual(section.Rows, want) {
		t.Errorf("Rows = %q, want %q", section.Rows, want)
	}
	if !strings.Contains(section.Note, "stores that could be read") {
		t.Errorf("Note = %q, want it to say the stores that could be read", section.Note)
	}
	if strings.Contains(section.Note, "in every store") {
		t.Errorf("Note = %q, want it not to say closed beads drop in every store", section.Note)
	}
}

// A store's closed-bead answer is kept for five minutes: a second read within
// that time asks no store, one after it asks again, and a failed store at once.
func TestDoltRespawnKeepsTheClosedRead(t *testing.T) {
	t.Parallel()
	town := doltDispatchTown(t, "alpha")
	doltRespawnRoutes(t, town, `{"prefix":"hq-","path":"."}`+"\n"+`{"prefix":"alpha-","path":"alpha/mayor/rig"}`+"\n")
	counts := []polecat.RespawnCount{doltRespawnCounted("hq-1", 3, 3), doltRespawnCounted("alpha-1", 3, 3), doltRespawnCounted("hq-open", 3, 3)}
	readCounts := func(string) ([]polecat.RespawnCount, error) { return counts, nil }
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	boom := errors.New("bd list: connection refused")
	failing := false
	var asked []string
	closed := func(_ string, store string, _ []string) ([]*beads.Issue, error) {
		asked = append(asked, store)
		if store == "alpha" && failing {
			return nil, boom
		}
		return doltDispatchIssues(store + "-1"), nil
	}
	read := newDoltRespawnSection(readCounts, closed, func() time.Time { return now })
	call := func() dashboard.DoltSection {
		section, err := read(withDoltTownRoot(context.Background(), town), time.Time{})
		if err != nil {
			t.Fatalf("the respawn section read: %v", err)
		}
		return section
	}
	if got, want := call().Rows, [][]string{{"at limit", "hq-open", "3", "3"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Rows = %q, want %q: the kept answer drops the closed beads", got, want)
	}
	steps := []struct {
		advance time.Duration
		fail    bool
		want    []string
	}{
		{time.Minute, false, []string{"hq", "alpha"}},
		{doltRespawnClosedTTL - time.Minute, true, []string{"hq", "alpha", "hq", "alpha"}},
		{time.Second, true, []string{"hq", "alpha", "hq", "alpha", "alpha"}},
	}
	for _, step := range steps {
		now = now.Add(step.advance)
		failing = step.fail
		call()
		if !reflect.DeepEqual(asked, step.want) {
			t.Errorf("after %s the reads asked %q, want %q", step.advance, asked, step.want)
		}
	}
}

// Each store's closed-bead reader gets only its own ids, sorted; a store with
// no counted id is not asked, so a foreign-prefix refusal leaves no row.
func TestDoltRespawnAsksEachStoreOnlyItsOwnIDs(t *testing.T) {
	t.Parallel()
	town := doltDispatchTown(t, "alpha", "beta")
	doltRespawnRoutes(t, town, `{"prefix":"hq-","path":"."}`+"\n"+`{"prefix":"alpha-","path":"alpha/mayor/rig"}`+"\n"+`{"prefix":"beta-","path":"beta/mayor/rig"}`+"\n")
	cases := []struct {
		counts []string
		asked  map[string][]string
		rows   [][]string
	}{
		{[]string{"alpha-open", "alpha-1", "beta-open", "beta-1", "hq-open", "hq-1"}, map[string][]string{"hq": {"hq-1", "hq-open"}, "alpha": {"alpha-1", "alpha-open"}, "beta": {"beta-1", "beta-open"}}, [][]string{{"at limit", "alpha-open", "3", "3"}, {"at limit", "beta-open", "3", "3"}, {"at limit", "hq-open", "3", "3"}}},
		{[]string{"hq-1", "hq-open", "alpha-1", "alpha-open"}, map[string][]string{"hq": {"hq-1", "hq-open"}, "alpha": {"alpha-1", "alpha-open"}}, [][]string{{"at limit", "hq-open", "3", "3"}, {"at limit", "alpha-open", "3", "3"}}},
	}
	for _, tc := range cases {
		var counts []polecat.RespawnCount
		for _, id := range tc.counts {
			counts = append(counts, doltRespawnCounted(id, 3, 3))
		}
		closed := func(_, store string, ids []string) ([]*beads.Issue, error) {
			want, ok := tc.asked[store]
			if !ok || !reflect.DeepEqual(ids, want) {
				return nil, fmt.Errorf("store %s asked about foreign ids %q, want %q", store, ids, want)
			}
			var found []*beads.Issue
			for _, id := range ids {
				if !strings.HasSuffix(id, "open") {
					found = append(found, &beads.Issue{ID: id})
				}
			}
			return found, nil
		}
		section, err := readDoltRespawnSection(withDoltTownRoot(context.Background(), town),
			func(string) ([]polecat.RespawnCount, error) { return counts, nil }, closed)
		if err != nil {
			t.Fatalf("readDoltRespawnSection: %v", err)
		}
		if !reflect.DeepEqual(section.Rows, tc.rows) {
			t.Errorf("Rows = %q, want %q", section.Rows, tc.rows)
		}
	}
}

// A counted id with no route and one routed to an unlisted store stay shown,
// named by prefix in one "unreadable" row.
func TestDoltRespawnNamesAnUnroutedPrefix(t *testing.T) {
	t.Parallel()
	town := doltDispatchTown(t, "alpha")
	doltRespawnRoutes(t, town, `{"prefix":"hq-","path":"."}`+"\n"+`{"prefix":"alpha-","path":"alpha/mayor/rig"}`+"\n"+`{"prefix":"beta-","path":"beta/mayor/rig"}`+"\n")
	counts := []polecat.RespawnCount{doltRespawnCounted("hq-1", 3, 3), doltRespawnCounted("alpha-1", 3, 3), doltRespawnCounted("beta-1", 3, 3), doltRespawnCounted("qqq-1", 3, 3), doltRespawnCounted("qqq-2", 3, 3)}
	closed := func(_, store string, _ []string) ([]*beads.Issue, error) {
		if store == "hq" {
			return doltDispatchIssues("hq-1"), nil
		}
		return nil, nil
	}
	section, err := readDoltRespawnSection(withDoltTownRoot(context.Background(), town),
		func(string) ([]polecat.RespawnCount, error) { return counts, nil }, closed)
	if err != nil {
		t.Fatalf("readDoltRespawnSection: %v", err)
	}
	want := [][]string{
		{"at limit", "alpha-1", "3", "3"}, {"at limit", "beta-1", "3", "3"}, {"at limit", "qqq-1", "3", "3"}, {"at limit", "qqq-2", "3", "3"},
		{"unreadable", "no store in the routes for: beta-, qqq-", "", ""},
	}
	if !reflect.DeepEqual(section.Rows, want) {
		t.Errorf("Rows = %q, want %q", section.Rows, want)
	}
}

// A routes file that cannot be read fails the section with "reading the routes".
func TestDoltRespawnRefusesUnreadableRoutes(t *testing.T) {
	t.Parallel()
	town := doltDispatchTown(t, "alpha")
	if err := os.MkdirAll(filepath.Join(town, ".beads", beads.RoutesFileName), 0o755); err != nil {
		t.Fatal(err)
	}
	counts := []polecat.RespawnCount{doltRespawnCounted("alpha-1", 3, 3)}
	_, err := readDoltRespawnSection(withDoltTownRoot(context.Background(), town),
		func(string) ([]polecat.RespawnCount, error) { return counts, nil },
		func(string, string, []string) ([]*beads.Issue, error) { return nil, nil })
	if err == nil || !strings.Contains(err.Error(), "reading the routes") {
		t.Errorf("readDoltRespawnSection answered %v, want a refusal saying reading the routes", err)
	}
}
