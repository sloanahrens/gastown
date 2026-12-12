package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/constants"
)

// pinOMConfigAbsent answers a tick's rig .om.json read with nil bytes so the unit tier starts no git (gt-qhk1ri).
func pinOMConfigAbsent(d *Daemon) {
	d.omConfigRead = func(string) ([]byte, error) { return nil, nil }
}

// omConfigGit answers readRigOMConfig's two reads, with failList and failShow naming the rigs whose listing and show fail (gt-qhk1ri).
func omConfigGit(file map[string]string, failList, failShow map[string]bool, calls *[][]string) func(args ...string) (string, error) {
	return func(args ...string) (string, error) {
		*calls = append(*calls, args)
		bare := strings.TrimPrefix(args[0], "--git-dir=")
		rig := filepath.Base(filepath.Dir(bare))
		if _, err := os.Stat(bare); err != nil {
			return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		switch args[1] {
		case "ls-tree":
			if failList[rig] {
				return "", errors.New("git ls-tree: listing refused")
			}
			if _, ok := file[rig]; ok {
				return ".om.json", nil
			}
			return "", nil
		case "show":
			if failShow[rig] {
				return "", errors.New("git show: show refused")
			}
			return file[rig], nil
		}
		return "", fmt.Errorf("git %s: unexpected subcommand", strings.Join(args, " "))
	}
}

func TestOMRubricCollectReadsTheRigsBareRepo(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	town := f.d.config.TownRoot
	files := map[string]string{
		"omits":     `{"rubric":[{"name":"fail-open-branch"}]}`,
		"both":      `{"rubric":[{"name":"fail-open-branch"},{"name":"alarming-branch"}]}`,
		"norubric":  `{}`,
		"badjson":   `not json`,
		"fail-show": `{"rubric":[{"name":"fail-open-branch"},{"name":"alarming-branch"}]}`,
	}
	failList := map[string]bool{"fail-list": true}
	failShow := map[string]bool{"fail-show": true}
	for _, rig := range []string{"omits", "both", "norubric", "badjson", "empty", "fail-list", "fail-show"} {
		if err := os.MkdirAll(filepath.Join(town, rig, constants.DirRepoGit), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var calls [][]string
	f.src.landingRigs = func() []string {
		return []string{"omits", "both", "norubric", "badjson", "empty", "gone", "fail-list", "fail-show"}
	}
	git := omConfigGit(files, failList, failShow, &calls)
	f.src.omConfig = func(rig string) ([]byte, error) { return readRigOMConfig(town, rig, git) }

	st := f.tick(t, now)
	for _, rig := range []string{"both", "norubric", "empty"} {
		if it, ok := attention.Find(st, attention.RuleOMRubric+":"+rig); ok {
			t.Errorf("rig %s: item %+v, want none", rig, it)
		}
	}
	for _, rig := range []string{"omits", "badjson", "gone", "fail-list", "fail-show"} {
		it, ok := attention.Find(st, attention.RuleOMRubric+":"+rig)
		if !ok {
			t.Fatalf("rig %s: no item, want one saying the file could not be read", rig)
		}
		want := "could not be read"
		if rig == "omits" {
			want = "omits alarming-branch"
		}
		if !strings.Contains(it.Summary, rig) || !strings.Contains(it.Summary, want) {
			t.Errorf("rig %s: summary = %q, want it to name the rig and %q", rig, it.Summary, want)
		}
	}

	wantDir := "--git-dir=" + constants.RigBareRepoPath(filepath.Join(town, "both"))
	read := false
	for _, call := range calls {
		if call[0] != wantDir {
			continue
		}
		switch got := strings.Join(call[1:], " "); got {
		case "ls-tree --name-only origin/main -- .om.json", "show origin/main:.om.json":
			read = true
		default:
			t.Errorf("git call = %q, want the ls-tree or show read", got)
		}
	}
	if !read {
		t.Errorf("calls = %v, want the reads against %s", calls, wantDir)
	}

	files["omits"] = `{"rubric":[{"name":"fail-open-branch"},{"name":"alarming-branch"}]}`
	st = f.tick(t, now.Add(time.Minute))
	if it, ok := attention.Find(st, attention.RuleOMRubric+":omits"); ok {
		t.Fatalf("item = %+v, want the omitted-criterion item cleared", it)
	}

	if items, err := collectorFor(t, &attentionSources{}, attention.KindOMRubric).collect(t.Context()); err != nil || len(items) != 0 {
		t.Fatalf("items = %+v err = %v, want none for a nil read", items, err)
	}
}

// TestOMRubricRefusesARigNameThatIsNotPlain: such a rig is the unreadable item and runs no git call (gt-trbqpy).
func TestOMRubricRefusesARigNameThatIsNotPlain(t *testing.T) {
	t.Parallel()
	bad := []string{"", "a/b", `a\b`, ".", ".."}
	calls := 0
	git := func(...string) (string, error) { calls++; return "", nil }
	src := &attentionSources{
		landingRigs: func() []string { return bad },
		omConfig:    func(rig string) ([]byte, error) { return readRigOMConfig(t.TempDir(), rig, git) },
	}
	items, err := collectorFor(t, src, attention.KindOMRubric).collect(t.Context())
	if err != nil || len(items) != len(bad) || calls != 0 {
		t.Fatalf("items = %+v err = %v git calls = %d, want one unreadable item per rig and no git call", items, err, calls)
	}
	for _, it := range items {
		if !strings.Contains(it.Summary, it.Rig) || !strings.Contains(it.Summary, "could not be read") {
			t.Errorf("item = %+v, want it to name its rig and say the file could not be read", it)
		}
	}
}

// TestOMRubricCollectReadsOriginMainNotLocalMain: a rig whose origin/main names both
// defaults while its stale local main names neither raises no item, and one whose
// origin/main cannot be resolved is the could-not-be-read item (gt-r5rrhp).
func TestOMRubricCollectReadsOriginMainNotLocalMain(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	const both = `{"rubric":[{"name":"fail-open-branch"},{"name":"alarming-branch"}]}`
	refs := map[string]map[string]string{
		"stale": {"origin/main": both, "main": `{"rubric":[{"name":"other"}]}`},
		"gone":  {"main": both},
	}
	f.src.landingRigs = func() []string { return []string{"stale", "gone"} }
	git := func(args ...string) (string, error) {
		rig := filepath.Base(filepath.Dir(strings.TrimPrefix(args[0], "--git-dir=")))
		ref := ""
		switch args[1] {
		case "ls-tree":
			ref = args[3]
		case "show":
			ref, _, _ = strings.Cut(args[2], ":")
		default:
			return "", fmt.Errorf("git %s: unexpected subcommand", strings.Join(args, " "))
		}
		raw, ok := refs[rig][ref]
		if !ok {
			return "", fmt.Errorf("git %s: unknown revision %s", args[1], ref)
		}
		if args[1] == "ls-tree" {
			return ".om.json", nil
		}
		return raw, nil
	}
	f.src.omConfig = func(rig string) ([]byte, error) { return readRigOMConfig(f.d.config.TownRoot, rig, git) }

	st := f.tick(t, now)
	if it, ok := attention.Find(st, attention.RuleOMRubric+":stale"); ok {
		t.Errorf("rig stale: item %+v, want none from the origin/main rubric", it)
	}
	if it, ok := attention.Find(st, attention.RuleOMRubric+":gone"); !ok || !strings.Contains(it.Summary, "could not be read") {
		t.Errorf("rig gone: item %+v present %v, want the could-not-be-read item", it, ok)
	}
}
