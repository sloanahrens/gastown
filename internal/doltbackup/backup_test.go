package doltbackup

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var night = time.Date(2026, 10, 1, 3, 5, 0, 0, time.UTC)

// commitNight writes a complete backup for the night daysAgo before night.
func commitNight(t *testing.T, root string, daysAgo int, dbs ...string) string {
	t.Helper()
	started := night.AddDate(0, 0, -daysAgo)
	for _, db := range dbs {
		if err := os.MkdirAll(filepath.Join(PartialDir(root, started), db), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	path, err := Commit(root, Manifest{Started: started, Finished: started.Add(time.Minute), Databases: dbs, Method: "test"})
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	return path
}

func names(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestRootIsOutsideTheTown(t *testing.T) {
	t.Parallel()
	if got := Root("/Users/x"); got != "/Users/x/gt-backups/dolt" {
		t.Errorf("Root = %s", got)
	}
	if got := Dir("/r", night); got != "/r/2026-10-01" {
		t.Errorf("Dir = %s", got)
	}
	if got := PartialDir("/r", night); got != "/r/2026-10-01.partial" {
		t.Errorf("PartialDir = %s", got)
	}
}

// env is an injected environment: the test never sets the process environment.
func env(vars map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := vars[k]
		return v, ok
	}
}

func homeAt(dir string) func() (string, error) {
	return func() (string, error) { return dir, nil }
}

func TestDefaultRootUsesTheEnvironmentOverride(t *testing.T) {
	t.Parallel()
	got, err := defaultRoot(env(map[string]string{RootEnv: "/a/b"}), homeAt("/Users/x"))
	if err != nil {
		t.Fatalf("defaultRoot: %v", err)
	}
	if got != "/a/b" {
		t.Errorf("defaultRoot = %s, want /a/b", got)
	}
}

func TestDefaultRootWithoutOverrideIsUnchanged(t *testing.T) {
	t.Parallel()
	got, err := defaultRoot(env(nil), homeAt("/Users/x"))
	if err != nil {
		t.Fatalf("defaultRoot: %v", err)
	}
	if got != "/Users/x/gt-backups/dolt" {
		t.Errorf("defaultRoot = %s, want /Users/x/gt-backups/dolt", got)
	}
}

func TestDefaultRootRefusesARelativeOverride(t *testing.T) {
	t.Parallel()
	_, err := defaultRoot(env(map[string]string{RootEnv: "backups/dolt"}), homeAt("/Users/x"))
	if err == nil {
		t.Fatal("defaultRoot accepted a relative override")
	}
	if !strings.Contains(err.Error(), RootEnv) {
		t.Errorf("error %q does not name %s", err, RootEnv)
	}
}

func TestDefaultRootRefusesAnEmptyButSetOverride(t *testing.T) {
	t.Parallel()
	_, err := defaultRoot(env(map[string]string{RootEnv: ""}), homeAt("/Users/x"))
	if err == nil {
		t.Fatal("defaultRoot fell back on an empty override")
	}
	if !strings.Contains(err.Error(), RootEnv) {
		t.Errorf("error %q does not name %s", err, RootEnv)
	}
}

func TestDefaultRootPropagatesAHomeError(t *testing.T) {
	t.Parallel()
	want := errors.New("no home")
	_, err := defaultRoot(env(nil), func() (string, error) { return "", want })
	if !errors.Is(err, want) {
		t.Errorf("defaultRoot error = %v, want %v", err, want)
	}
}

func TestHeldReportsTheNightsDatabases(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if dbs, ok := Held(root, night); ok || len(dbs) != 0 {
		t.Fatalf("Held on an empty root = %v, %v, want no night", dbs, ok)
	}

	commitNight(t, root, 0, "gt", "hq")

	dbs, ok := Held(root, night)
	if !ok {
		t.Fatal("Held = false after Commit")
	}
	if got := strings.Join(dbs, ","); got != "gt,hq" {
		t.Errorf("Held = %s, want gt,hq", got)
	}
}

func TestCommitRenamesPartialAndWritesManifest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if Taken(root, night) {
		t.Fatal("empty root reports a backup taken")
	}
	path := commitNight(t, root, 0, "gt", "hq")

	if path != Dir(root, night) {
		t.Errorf("Commit path = %s, want %s", path, Dir(root, night))
	}
	if !Taken(root, night) {
		t.Error("Taken = false after Commit")
	}
	if _, err := os.Stat(PartialDir(root, night)); !os.IsNotExist(err) {
		t.Errorf("partial dir still present: %v", err)
	}
	b, ok, err := Newest(root)
	if err != nil || !ok {
		t.Fatalf("Newest = %v, %v", ok, err)
	}
	if !b.Has("hq") || b.Has("be") || !b.Manifest.Finished.Equal(night.Add(time.Minute)) {
		t.Errorf("manifest = %+v", b.Manifest)
	}

	// A night is written once.
	if err := os.MkdirAll(PartialDir(root, night), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(root, Manifest{Started: night}); err == nil {
		t.Error("second Commit for the same night succeeded")
	}
}

func TestLastForFindsTheNewestNightHoldingTheDatabase(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	commitNight(t, root, 2, "hq", "old")
	commitNight(t, root, 1, "hq")

	b, ok, err := LastFor(root, "old")
	if err != nil || !ok || filepath.Base(b.Path) != "2026-09-29" {
		t.Errorf("LastFor(old) = %v, %v, %v; want 2026-09-29", b.Path, ok, err)
	}
	if got := b.Age(night); got != 2*24*time.Hour-time.Minute {
		t.Errorf("Age = %v, want 47h59m", got)
	}
	if _, ok, _ := LastFor(root, "new"); ok {
		t.Error("LastFor(new) found a backup that does not hold it")
	}
}

func TestListSkipsPartialsAndUnfinishedNights(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	commitNight(t, root, 2, "hq")
	commitNight(t, root, 1, "hq")
	for _, dir := range []string{"2026-10-01.partial", "2026-09-20", "notes"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	all, err := List(root)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, b := range all {
		got = append(got, filepath.Base(b.Path))
	}
	if want := []string{"2026-09-29", "2026-09-30"}; !reflect.DeepEqual(got, want) {
		t.Errorf("List = %v, want %v", got, want)
	}

	missing, err := List(filepath.Join(root, "nope"))
	if err != nil || len(missing) != 0 {
		t.Errorf("List of a missing root = %v, %v; want none", missing, err)
	}
}

func TestRotateKeepsFourteenAndOnlyTouchesItsOwnNames(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for daysAgo := 15; daysAgo >= 0; daysAgo-- {
		commitNight(t, root, daysAgo, "hq")
	}
	// A crashed night, a dated dir with no manifest, and an operator's files.
	for _, dir := range []string{"2026-09-15.partial", "2026-09-14", "keep-me"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "README"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}

	removed, err := Rotate(root, Keep)
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	wantRemoved := []string{"2026-09-14", "2026-09-15.partial", "2026-09-16", "2026-09-17"}
	if !reflect.DeepEqual(removed, wantRemoved) {
		t.Errorf("removed = %v, want %v", removed, wantRemoved)
	}
	got := strings.Join(names(t, root), ",")
	want := "2026-09-18,2026-09-19,2026-09-20,2026-09-21,2026-09-22,2026-09-23,2026-09-24,2026-09-25,2026-09-26,2026-09-27,2026-09-28,2026-09-29,2026-09-30,2026-10-01,README,keep-me"
	if got != want {
		t.Errorf("after rotation: %s, want %s", got, want)
	}
	if all, err := List(root); err != nil || len(all) != 14 {
		t.Errorf("List after rotation = %d backups, %v; want 14", len(all), err)
	}

	// Rotating again is a no-op.
	if removed, err := Rotate(root, Keep); err != nil || len(removed) != 0 {
		t.Errorf("second Rotate removed %v, %v", removed, err)
	}
}

func TestRotateMissingRoot(t *testing.T) {
	t.Parallel()
	removed, err := Rotate(filepath.Join(t.TempDir(), "absent"), Keep)
	if err != nil || len(removed) != 0 {
		t.Errorf("Rotate of a missing root = %v, %v", removed, err)
	}
}

// A dated directory whose manifest cannot be read is not a night that never
// finished: only a missing manifest says that. A transient read error must
// not doom a complete backup, so the night is kept and reported (G8).
func TestRotateKeepsABackupWithAnUnreadableManifest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for daysAgo := 9; daysAgo >= 0; daysAgo-- {
		commitNight(t, root, daysAgo, "hq")
	}
	// The newest night's manifest is truncated, as a partial write leaves it.
	newest := filepath.Base(Dir(root, night))
	if err := os.WriteFile(filepath.Join(root, newest, ManifestName), []byte(`{"started":`), 0o644); err != nil {
		t.Fatal(err)
	}

	removed, err := Rotate(root, Keep)
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	for _, name := range removed {
		if name == newest {
			t.Errorf("Rotate doomed the backup %s: an unreadable manifest is not a missing one", newest)
		}
	}
	if _, err := os.Stat(filepath.Join(root, newest)); err != nil {
		t.Errorf("the night with the unreadable manifest is gone: %v", err)
	}
	// A night with no manifest at all is still a night that never finished.
	unfinished := "2026-09-13"
	if err := os.MkdirAll(filepath.Join(root, unfinished), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Rotate(root, Keep); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, unfinished)); !os.IsNotExist(err) {
		t.Errorf("a dated directory with no manifest survived rotation: %v", err)
	}
}

// TestManifestCountsRoundTrip: the counts a manifest carries come back
// unchanged, and a backup.json written without counts reads with no entry for
// any database. An absent entry is unknown, never zero.
func TestManifestCountsRoundTrip(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	commitNight(t, root, 1, "hq")
	if err := os.MkdirAll(filepath.Join(PartialDir(root, night), "hq"), 0o755); err != nil {
		t.Fatal(err)
	}
	want := map[string]CopyCounts{
		"hq": {Before: RowCounts{Issues: 407, Events: 9000}, After: RowCounts{Issues: 1671, Events: 9400}},
	}
	if _, err := Commit(root, Manifest{Started: night, Finished: night.Add(time.Minute), Databases: []string{"hq"}, Method: "test", Counts: want}); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	all, err := List(root)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("List found %d backups, want 2", len(all))
	}
	if _, ok := all[0].Manifest.Counts["hq"]; ok {
		t.Errorf("a backup.json without counts reads an entry for hq: %+v", all[0].Manifest.Counts)
	}
	if got := all[1].Manifest.Counts; !reflect.DeepEqual(got, want) {
		t.Errorf("Counts = %+v, want %+v", got, want)
	}
}
