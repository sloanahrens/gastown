package scorecard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/jev/battery"
	"github.com/steveyegge/gastown/internal/jev/conflict"
	"github.com/steveyegge/gastown/internal/jev/submission"
	"github.com/steveyegge/gastown/internal/land"
)

// TestScorecardConflictQuestionIDsMatchLogKeys fails when the adapter's question
// ids drift from the answer keys the conflict log writes.
func TestScorecardConflictQuestionIDsMatchLogKeys(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(conflict.Line{Bead: "gt-a", Other: "gt-b", Answers: conflict.Answers{}})
	if err != nil {
		t.Fatal(err)
	}
	var line struct {
		Answers map[string]json.RawMessage `json:"answers"`
	}
	if err := json.Unmarshal(raw, &line); err != nil {
		t.Fatal(err)
	}
	for _, id := range []QuestionID{qSameFiles, qSameFunction, qRisk} {
		if _, ok := line.Answers[string(id)]; !ok {
			t.Errorf("the conflict log has no answer key %q", id)
		}
	}
}

func TestConflictAdapterParsesAPair(t *testing.T) {
	t.Parallel()
	a := newConflictAdapter(t.TempDir(), nil)
	raw := conflictLine(t, "gt-b", "gt-a", 0.8, 0.2, 2)

	item, err := a.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if item.ID != "gt-b+gt-a" || item.Model != "jev-test-1" {
		t.Errorf("item = %s model %q, want gt-b+gt-a from jev-test-1", item.ID, item.Model)
	}
	if got := item.Refs[refConflictBead] + "," + item.Refs[refConflictOther]; got != "gt-b,gt-a" {
		t.Errorf("refs = %s, want gt-b,gt-a", got)
	}
	if v := item.Answers[qSameFiles].Noul; v == nil || *v != 0.8 {
		t.Errorf("same_files = %v, want 0.8", v)
	}
	if v := item.Answers[qRisk].Score; v == nil || *v != 2 {
		t.Errorf("risk = %v, want score 2", v)
	}
}

func TestConflictAdapterRejectsALineWithoutTwoBeads(t *testing.T) {
	t.Parallel()
	a := newConflictAdapter(t.TempDir(), nil)
	raw := conflictLine(t, "gt-b", "", 0.8, 0.2, 2)
	if _, err := a.Parse(raw); err == nil {
		t.Error("a line with no second bead must be skipped")
	}
}

// conflictLine is one conflict log line for the pair, with the given noul
// answers and risk score.
func conflictLine(t *testing.T, bead, other string, sameFiles, sameFunction float64, risk float64) []byte {
	t.Helper()
	at := time.Date(2026, 10, 21, 10, 20, 0, 0, time.UTC)
	raw, err := json.Marshal(conflict.Line{
		TS:              at,
		Bead:            bead,
		AttachedAt:      at,
		Other:           other,
		OtherAttachedAt: at.Add(-20 * time.Minute),
		Answers: conflict.Answers{
			SameFiles:    sameFiles,
			SameFunction: sameFunction,
			Risk:         conflict.RiskAnswer{Score: risk, Confidence: 0.5},
		},
		QuestionVersion: conflict.Version,
		Model:           "jev-test-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// conflictCase is one pair to label. commits are the files each commit of the
// main branch writes, in order; the landings and the daemon log name them.
type conflictCase struct {
	name string
	// commits writes each commit of the repo's main branch.
	commits []map[string]string
	// landings names the commit each bead landed, by bead ID. The record's base
	// is the commit before it.
	landings map[string]int
	// log is the daemon log lines the case writes, built from the commit shas.
	log func(sha []string) string
	// want is the label the pair gets.
	want Labeling
}

func TestConflictAdapterLabelsAPair(t *testing.T) {
	t.Parallel()
	cases := []conflictCase{
		{
			name: "shared file",
			commits: []map[string]string{
				{"base.txt": "base"},
				{"b.go": "b", "shared.go": "b"},
				{"a.go": "a", "shared.go": "a"},
			},
			landings: map[string]int{"gt-b": 1, "gt-a": 2},
			want:     Labeling{Labeled: true, Labels: map[QuestionID]bool{qSameFiles: true}, Rule: ruleConflictSharedFile},
		},
		{
			name: "disjoint files",
			commits: []map[string]string{
				{"base.txt": "base"},
				{"b.go": "b"},
				{"a.go": "a"},
			},
			landings: map[string]int{"gt-b": 1, "gt-a": 2},
			want:     Labeling{Labeled: true, Labels: map[QuestionID]bool{qSameFiles: false}, Rule: ruleConflictDisjointFiles},
		},
		{
			name: "one bead never landed",
			commits: []map[string]string{
				{"base.txt": "base"},
				{"b.go": "b"},
			},
			landings: map[string]int{"gt-b": 1},
			want:     Labeling{},
		},
		{
			name: "rejected against a target that held the other's landing",
			commits: []map[string]string{
				{"base.txt": "base"},
				{"b.go": "b"},
				{"a.go": "a"},
			},
			landings: map[string]int{"gt-b": 1, "gt-a": 2},
			log: func(sha []string) string {
				// gt-a was merged onto the tip at commit 2, which holds gt-b's
				// landed commit, and the merge conflicted there. The rejection
				// names that tip itself.
				return mergeLine("gt-a", sha[2], sha[2], "cand1") + rejectLineTip("gt-a", "conflict", sha[2])
			},
			want: Labeling{Labeled: true, Labels: map[QuestionID]bool{qSameFiles: true}, Rule: ruleConflictRejectedAfterLanding},
		},
		{
			name: "rejected against a target from before the other landed",
			commits: []map[string]string{
				{"base.txt": "base"},
				{"b.go": "b"},
				{"a.go": "a"},
			},
			landings: map[string]int{"gt-b": 1, "gt-a": 2},
			log: func(sha []string) string {
				// The conflict was against the base, which does not hold gt-b. The
				// rejection cannot be attributed to this pair, so the pair stays
				// unlabeled: a conflict happened, and calling the beads disjoint
				// would be a wrong negative.
				return mergeLine("gt-a", sha[2], sha[0], "cand1") + rejectLine("gt-a", "conflict")
			},
			want: Labeling{},
		},
		{
			name: "rejected against a tip the clone does not hold",
			commits: []map[string]string{
				{"base.txt": "base"},
				{"b.go": "b"},
				{"a.go": "a"},
			},
			landings: map[string]int{"gt-b": 1, "gt-a": 2},
			log: func(sha []string) string {
				// The tip was never fetched into the clone, so ancestry settles
				// nothing and the pair stays unlabeled.
				return mergeLine("gt-a", sha[2], "deadbeef", "cand1") + rejectLine("gt-a", "conflict")
			},
			want: Labeling{},
		},
		{
			name: "a conflict on the first attempt names its target tip",
			commits: []map[string]string{
				{"base.txt": "base"},
				{"b.go": "b"},
				{"a.go": "a"},
			},
			landings: map[string]int{"gt-b": 1, "gt-a": 2},
			log: func(sha []string) string {
				// The first attempt conflicted, so it wrote no merge line: the
				// rejection line's own tip is all the record holds.
				return rejectLineTip("gt-a", "conflict", sha[2])
			},
			want: Labeling{Labeled: true, Labels: map[QuestionID]bool{qSameFiles: true}, Rule: ruleConflictRejectedAfterLanding},
		},
		{
			name: "a conflict after an earlier merge reads its own tip, not the stale merge tip",
			commits: []map[string]string{
				{"base.txt": "base"},
				{"b.go": "b"},
				{"a.go": "a"},
			},
			landings: map[string]int{"gt-b": 1, "gt-a": 2},
			log: func(sha []string) string {
				// gt-a's earlier attempt merged onto the base, before gt-b
				// landed there. This attempt conflicts on the tip that holds
				// gt-b, and only the rejection line names it.
				return mergeLine("gt-a", sha[2], sha[0], "cand1") + rejectLineTip("gt-a", "conflict", sha[2])
			},
			want: Labeling{Labeled: true, Labels: map[QuestionID]bool{qSameFiles: true}, Rule: ruleConflictRejectedAfterLanding},
		},
		{
			name: "a rejection of another kind is not a conflict",
			commits: []map[string]string{
				{"base.txt": "base"},
				{"b.go": "b"},
				{"a.go": "a"},
			},
			landings: map[string]int{"gt-b": 1, "gt-a": 2},
			log: func(sha []string) string {
				return mergeLine("gt-a", sha[2], sha[2], "cand1") + rejectLine("gt-a", "gate")
			},
			want: Labeling{Labeled: true, Labels: map[QuestionID]bool{qSameFiles: false}, Rule: ruleConflictDisjointFiles},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			repo, sha := linearHistory(c.commits)
			writeLandings(t, town, sha, c.landings)
			if c.log != nil {
				writeDaemonLog(t, town, c.log(sha))
			}
			a := newConflictAdapter(town, func() (ConflictRepo, error) { return repo, nil })
			item, err := a.Parse(conflictLine(t, "gt-b", "gt-a", 0.5, 0.5, 1))
			if err != nil {
				t.Fatal(err)
			}

			got, err := a.Label(context.Background(), item)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("label = %+v, want %+v", got, c.want)
			}
		})
	}
}

// A bead that forked before another landed stays disjoint from it when the
// landing record's base has advanced to a tip holding the other's work: the
// file set is the bead's own change from its fork point, and a diff against the
// base reads the target's changes since the fork backwards, as this bead's
// (gt-wu2ab).
func TestConflictAdapterLabelsATargetThatAdvancedAfterFork(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	repo, sha := linearHistory([]map[string]string{
		{"base.txt": "base"},
		{"a.go": "a"}, // gt-o's landing
	})
	// gt-b forked at the root, so gt-o's commit is not in its history.
	b := repo.fork(t, sha[0], map[string]string{"b.go": "b"})
	f, err := land.RigLandingsFile(town, conflict.RigName)
	if err != nil {
		t.Fatal(err)
	}
	appendLanding(t, f, "gt-o", sha[0], sha[1])
	// gt-b merged onto the tip gt-o left, so its base holds gt-o's landing.
	appendLanding(t, f, "gt-b", sha[1], b)

	a := newConflictAdapter(town, func() (ConflictRepo, error) { return repo, nil })
	item, err := a.Parse(conflictLine(t, "gt-b", "gt-o", 0.5, 0.5, 1))
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.Label(context.Background(), item)
	if err != nil {
		t.Fatal(err)
	}
	want := Labeling{Labeled: true, Labels: map[QuestionID]bool{qSameFiles: false}, Rule: ruleConflictDisjointFiles}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("label = %+v, want %+v", got, want)
	}
}

// TestConflictAdapterReadsEachRejectionsOwnTip pins the exact tips each
// conflict rejection is read against. A label only says the OR of the tips
// held the other's landing, so a stale merge tip read alongside the rejection's
// own tip would pass the label cases; the tip list does not.
func TestConflictAdapterReadsEachRejectionsOwnTip(t *testing.T) {
	t.Parallel()
	const stale, own = "aaaa111", "bbbb222"
	cases := []struct {
		name string
		log  string
		want []string
	}{
		{
			name: "a rejection's own tip replaces the earlier merge's tip",
			log:  mergeLine("gt-a", "1a2b3c", stale, "cand1") + rejectLineTip("gt-a", "conflict", own),
			want: []string{own},
		},
		{
			name: "a rejection without its own tip takes the last merge's tip",
			log:  mergeLine("gt-a", "1a2b3c", stale, "cand1") + rejectLine("gt-a", "conflict"),
			want: []string{stale},
		},
		{
			name: "a merge with no tip clears the one before it",
			log:  mergeLine("gt-a", "1a2b3c", stale, "cand1") + "2026/10/21 10:00:30 landing_worker: [land] gt-a: merged 9f8e7d onto main as cand2\n" + rejectLine("gt-a", "conflict"),
			want: nil,
		},
		{
			name: "a rejection with no tip and no earlier merge names nothing",
			log:  rejectLine("gt-a", "conflict"),
			want: nil,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeDaemonLog(t, town, c.log)
			a := newConflictAdapter(town, nil)
			if err := a.loadRejections(); err != nil {
				t.Fatal(err)
			}
			if got := a.rejections["gt-a"]; !reflect.DeepEqual(got, c.want) {
				t.Errorf("tips = %v, want %v", got, c.want)
			}
		})
	}
}

// landingWorkerConflictLine is the conflict rejection line the landing worker
// writes, with the target tip, as internal/land/land.go's Lander.reject formats
// it (land.go:1925) and the daemon log prefixes it. Keep the two in step: the
// scorecard reads this exact shape.
const landingWorkerConflictLine = "2026/10/21 10:01:00 landing_worker: [land] gt-a: rejected (conflict): merging conflicts in 1 file (target tip bbbb222)"

// TestConflictRejectionGoldenLineIsRead holds the landing worker's conflict
// rejection line and checks the reader's two regexes and the loader read it.
func TestConflictRejectionGoldenLineIsRead(t *testing.T) {
	t.Parallel()
	m := landRejectRe.FindStringSubmatch(landingWorkerConflictLine)
	if m == nil || m[1] != "gt-a" || m[2] != string(land.RejectConflict) {
		t.Fatalf("landRejectRe on the golden line = %q, want bead gt-a and kind conflict", m)
	}
	tm := landRejectTipRe.FindStringSubmatch(landingWorkerConflictLine)
	if tm == nil || tm[1] != "bbbb222" {
		t.Fatalf("landRejectTipRe on the golden line = %q, want tip bbbb222", tm)
	}

	town := t.TempDir()
	writeDaemonLog(t, town, mergeLine("gt-a", "1a2b3c", "aaaa111", "cand1")+landingWorkerConflictLine+"\n")
	a := newConflictAdapter(town, nil)
	if err := a.loadRejections(); err != nil {
		t.Fatal(err)
	}
	if got, want := a.rejections["gt-a"], []string{"bbbb222"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tips = %v, want %v", got, want)
	}
}

// TestConflictRejectionWithoutTargetTipFallsBack holds the conflict rejection
// line as the landing worker writes it when the rejection carries no target tip.
// The reader must not match the tip regex, and must fall back to the last merge
// line's tip for the same bead.
func TestConflictRejectionWithoutTargetTipFallsBack(t *testing.T) {
	t.Parallel()
	const noTipLine = "2026/10/21 10:01:00 landing_worker: [land] gt-a: rejected (conflict): merging conflicts in 1 file"
	if m := landRejectTipRe.FindStringSubmatch(noTipLine); m != nil {
		t.Fatalf("landRejectTipRe matched a line with no target tip: %q", m)
	}

	town := t.TempDir()
	writeDaemonLog(t, town, mergeLine("gt-a", "1a2b3c", "aaaa111", "cand1")+noTipLine+"\n")
	a := newConflictAdapter(town, nil)
	if err := a.loadRejections(); err != nil {
		t.Fatal(err)
	}
	if got, want := a.rejections["gt-a"], []string{"aaaa111"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tips = %v, want the last merge's tip %v", got, want)
	}
}

// TestConflictLabelTiplessRejectionNeverDisjoint pins that a conflict rejection
// with no target tip and no earlier merge line still stops its pair being
// labeled disjoint, whichever bead of the pair it names: the rejection is in no
// tip list, but it says a bead of the pair did conflict with something.
func TestConflictLabelTiplessRejectionNeverDisjoint(t *testing.T) {
	t.Parallel()
	for _, rejected := range []string{"gt-a", "gt-b"} {
		t.Run(rejected, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			repo, sha := linearHistory([]map[string]string{
				{"base.txt": "base"},
				{"b.go": "b"},
				{"a.go": "a"},
			})
			writeLandings(t, town, sha, map[string]int{"gt-b": 1, "gt-a": 2})
			writeDaemonLog(t, town, rejectLine(rejected, "conflict"))

			a := newConflictAdapter(town, func() (ConflictRepo, error) { return repo, nil })
			item, err := a.Parse(conflictLine(t, "gt-a", "gt-b", 0.5, 0.5, 1))
			if err != nil {
				t.Fatal(err)
			}
			lab, err := a.Label(context.Background(), item)
			if err != nil {
				t.Fatal(err)
			}
			if lab.Labeled && lab.Rule == ruleConflictDisjointFiles {
				t.Errorf("label = %+v, want a pair with a conflict rejection on %s never labeled disjoint", lab, rejected)
			}
			if a.unattributed != 1 {
				t.Errorf("unattributed = %d, want the tipless rejection still counted", a.unattributed)
			}
		})
	}
}

// A pair where neither bead landed and nothing was rejected labels nothing, and
// never opens the clone, because it has nothing to read there.
func TestConflictAdapterLeavesAnUnlandedPairAloneWithoutTheClone(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	a := newConflictAdapter(town, func() (ConflictRepo, error) {
		t.Error("the clone was opened for a pair with no landing and no rejection")
		return nil, fmt.Errorf("not opened")
	})
	item, err := a.Parse(conflictLine(t, "gt-b", "gt-a", 0.5, 0.5, 1))
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.Label(context.Background(), item)
	if err != nil {
		t.Fatal(err)
	}
	if got.Labeled {
		t.Errorf("label = %+v, want none", got)
	}
}

// linearRepo stands in for the bare clone with a main branch that runs in a
// line unless a test forks a commit off an earlier one. Each commit carries the
// full tree it leaves, so a diff reads either two trees as they stand or, for a
// three-dot range, the head against the two commits' merge base.
type linearRepo struct {
	order  []string
	parent map[string]string            // commit -> its parent, "" for a root
	tree   map[string]map[string]string // commit -> path -> content
}

func (r *linearRepo) Sync(context.Context) error { return nil }

func (r *linearRepo) Run(_ context.Context, args ...string) (string, error) {
	switch args[0] {
	case "diff":
		base, head, threeDot, err := r.rangeOf(args[len(args)-1])
		if err != nil {
			return "", err
		}
		if threeDot {
			if base, err = r.mergeBase(base, head); err != nil {
				return "", err
			}
		}
		return r.changed(base, head), nil
	case "merge-base":
		mb, err := r.mergeBase(args[1], args[2])
		if err != nil {
			return "", err
		}
		return mb + "\n", nil
	case "rev-parse":
		sha := strings.TrimSuffix(args[len(args)-1], "^{commit}")
		if _, err := r.index(sha); err != nil {
			return "", err
		}
		return sha + "\n", nil
	}
	return "", fmt.Errorf("unexpected git %s", args[0])
}

func (r *linearRepo) index(sha string) (int, error) {
	for i, c := range r.order {
		if c == sha {
			return i, nil
		}
	}
	return 0, fmt.Errorf("no commit %s", sha)
}

// rangeOf splits a diff range, base..head or base...head, and says which form
// it was.
func (r *linearRepo) rangeOf(spec string) (base, head string, threeDot bool, err error) {
	sep := ".."
	if strings.Contains(spec, "...") {
		sep, threeDot = "...", true
	}
	base, head, _ = strings.Cut(spec, sep)
	for _, c := range []string{base, head} {
		if _, err := r.index(c); err != nil {
			return "", "", false, err
		}
	}
	return base, head, threeDot, nil
}

// mergeBase is the newest commit both can reach, an error when they share none.
func (r *linearRepo) mergeBase(a, b string) (string, error) {
	reach := map[string]bool{}
	for c := a; c != ""; c = r.parent[c] {
		reach[c] = true
	}
	for c := b; c != ""; c = r.parent[c] {
		if reach[c] {
			return c, nil
		}
	}
	return "", fmt.Errorf("no merge base of %s and %s", a, b)
}

// changed lists the paths whose content differs between two commits' trees.
func (r *linearRepo) changed(from, to string) string {
	var names []string
	for path, content := range r.tree[to] {
		if r.tree[from][path] != content {
			names = append(names, path)
		}
	}
	for path := range r.tree[from] {
		if _, ok := r.tree[to][path]; !ok {
			names = append(names, path)
		}
	}
	sort.Strings(names)
	return strings.Join(names, "\n")
}

// fork adds a commit off an earlier one, standing in for a branch that forked
// before the commits after its parent landed.
func (r *linearRepo) fork(t *testing.T, parent string, changed map[string]string) string {
	t.Helper()
	if _, err := r.index(parent); err != nil {
		t.Fatal(err)
	}
	sha := fmt.Sprintf("c%d", len(r.order))
	r.order = append(r.order, sha)
	r.parent[sha] = parent
	r.tree[sha] = writeFiles(r.tree[parent], changed)
	return sha
}

// linearHistory makes a linear repo from the files each commit changed, and
// returns it with the commit names c0, c1, ... in order.
func linearHistory(commits []map[string]string) (*linearRepo, []string) {
	r := &linearRepo{parent: map[string]string{}, tree: map[string]map[string]string{}}
	prev := ""
	for i, changed := range commits {
		sha := fmt.Sprintf("c%d", i)
		r.order = append(r.order, sha)
		r.parent[sha] = prev
		r.tree[sha] = writeFiles(r.tree[prev], changed)
		prev = sha
	}
	return r, r.order
}

// writeFiles copies a tree with the given paths written over it.
func writeFiles(tree, changed map[string]string) map[string]string {
	out := make(map[string]string, len(tree)+len(changed))
	for path, content := range tree {
		out[path] = content
	}
	for path, content := range changed {
		out[path] = content
	}
	return out
}

// writeLandings records each bead's landing: its head is the commit it named,
// and its base is the commit before that.
func writeLandings(t *testing.T, town string, sha []string, landings map[string]int) {
	t.Helper()
	f, err := land.RigLandingsFile(town, conflict.RigName)
	if err != nil {
		t.Fatal(err)
	}
	for bead, i := range landings {
		base := ""
		if i > 0 {
			base = sha[i-1]
		}
		appendLanding(t, f, bead, base, sha[i])
	}
}

// appendLanding records one bead's landing from base to head.
func appendLanding(t *testing.T, f *land.LandingsFile, bead, base, head string) {
	t.Helper()
	if err := f.Append(land.LandingRecord{
		BeadID:       bead,
		Rig:          conflict.RigName,
		Branch:       "polecat/x/" + bead,
		Head:         head,
		Base:         base,
		Target:       "main",
		LandedCommit: head,
		LandedAt:     time.Date(2026, 10, 21, 10, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatal(err)
	}
}

// writeDaemonLog writes the daemon log the rejection reader parses.
func writeDaemonLog(t *testing.T, town, lines string) {
	t.Helper()
	dir := filepath.Join(town, "daemon")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "daemon.log"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
}

// mergeLine is the landing worker's merge line for bead: its head, the target
// tip it merged onto, and the candidate.
func mergeLine(bead, head, tip, cand string) string {
	return fmt.Sprintf("2026/10/21 10:00:00 landing_worker: [land] %s: merged %s onto main (%s) as %s\n", bead, head, tip, cand)
}

// rejectLine is the landing worker's rejection line for bead, of kind.
func rejectLine(bead, kind string) string {
	return fmt.Sprintf("2026/10/21 10:01:00 landing_worker: [land] %s: rejected (%s): merging conflicts in 1 file\n", bead, kind)
}

// rejectLineTip is the landing worker's rejection line for a conflict, carrying
// the target tip the merge was built on.
func rejectLineTip(bead, kind, tip string) string {
	return fmt.Sprintf("2026/10/21 10:01:00 landing_worker: [land] %s: rejected (%s): merging conflicts in 1 file (target tip %s)\n", bead, kind, tip)
}

// syncCounter counts the fetches a conflict repo is asked for.
type syncCounter struct {
	ConflictRepo
	synced int
}

func (s *syncCounter) Sync(ctx context.Context) error {
	s.synced++
	return s.ConflictRepo.Sync(ctx)
}

// A fetch into the submission battery's shared clone waits out the clone's
// fetch lock instead of racing it: two fetches into one clone fail each other,
// and a failed Sync lost the scorecard its run. Before the fix the fetch ran
// under no lock at all.
func TestConflictAdapterFetchTakesTheCloneFetchLock(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	repo, _ := linearHistory([]map[string]string{{"base.txt": "base"}})
	counted := &syncCounter{ConflictRepo: repo}
	a := newConflictAdapter(town, func() (ConflictRepo, error) {
		return submission.FetchLocked{Cloner: counted, TownRoot: town}, nil
	})

	release, err := battery.Lock(submission.FetchLockPath(town))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if _, err := a.clone(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("clone with the fetch lock held = %v, want the wait to end with the ctx", err)
	}
	if counted.synced != 0 {
		t.Errorf("fetched %d times under a held lock, want 0", counted.synced)
	}

	// Once the battery lets go, the same adapter fetches.
	release()
	if _, err := a.clone(context.Background()); err != nil {
		t.Fatalf("clone after the lock was released = %v, want it to fetch", err)
	}
	if counted.synced != 1 {
		t.Errorf("fetched %d times, want 1", counted.synced)
	}
}

// TestRejectedAfterNeedsMoreThanAncestry checks a conflict reached only through
// a stale target tip does not attribute the pair. The merge line's tip holds
// gt-b's landing by ancestry, but the rejection names no tip of its own, so the
// tip is borrowed from the earlier merge. The conflict still rules out a
// disjoint label, so the pair stays unlabeled.
func TestRejectedAfterNeedsMoreThanAncestry(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	repo, sha := linearHistory([]map[string]string{
		{"base.txt": "base"},
		{"b.go": "b"},
		{"a.go": "a"},
	})
	writeLandings(t, town, sha, map[string]int{"gt-b": 1, "gt-a": 2})
	writeDaemonLog(t, town, mergeLine("gt-a", sha[2], sha[1], "cand1")+rejectLine("gt-a", "conflict"))

	a := newConflictAdapter(town, func() (ConflictRepo, error) { return repo, nil })
	item, err := a.Parse(conflictLine(t, "gt-b", "gt-a", 0.5, 0.5, 1))
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.Label(context.Background(), item)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Labeling{}); !reflect.DeepEqual(got, want) {
		t.Errorf("label = %+v, want %+v", got, want)
	}
}

// A rejection line that names no target tip counts as a rejection but cannot
// attribute a landing, and the report's context says how many were so.
func TestConflictContextCountsRejectionsWithoutAOwnTip(t *testing.T) {
	t.Parallel()
	const noTipLine = "2026/10/21 10:02:00 landing_worker: [land] gt-b: rejected (conflict): merging conflicts in 1 file"
	town := t.TempDir()
	writeDaemonLog(t, town, mergeLine("gt-b", "1a2b3c", "aaaa111", "cand1")+landingWorkerConflictLine+"\n"+noTipLine+"\n")
	a := newConflictAdapter(town, nil)
	if err := a.loadRejections(); err != nil {
		t.Fatal(err)
	}
	got := a.Context()
	if len(got) != 1 || !strings.Contains(got[0], "1 of 2 conflict rejection(s)") {
		t.Errorf("Context = %q, want one line naming 1 of 2 rejections", got)
	}

	// A rejection with no tip and no earlier merge line to borrow one from is
	// the worst case: it reaches neither tip list, yet is reported.
	town = t.TempDir()
	writeDaemonLog(t, town, landingWorkerConflictLine+"\n"+noTipLine+"\n")
	a = newConflictAdapter(town, nil)
	if err := a.loadRejections(); err != nil {
		t.Fatal(err)
	}
	if got := a.Context(); len(got) != 1 || !strings.Contains(got[0], "1 of 2 conflict rejection(s)") {
		t.Errorf("Context = %q, want the tipless rejection counted too", got)
	}

	town = t.TempDir()
	writeDaemonLog(t, town, landingWorkerConflictLine+"\n")
	a = newConflictAdapter(town, nil)
	if err := a.loadRejections(); err != nil {
		t.Fatal(err)
	}
	if got := a.Context(); got != nil {
		t.Errorf("Context = %q, want none when every rejection names its tip", got)
	}
}

// diffCounter counts the diff runs a conflict repo is asked for, so a test can
// say what the cache saved.
type diffCounter struct {
	ConflictRepo
	diffs int
}

func (d *diffCounter) Run(ctx context.Context, args ...string) (string, error) {
	if args[0] == "diff" {
		d.diffs++
	}
	return d.ConflictRepo.Run(ctx, args...)
}

// conflictFilesCachePath is where an adapter keeps a landing's changed files.
func conflictFilesCachePath(town string) string {
	return filepath.Join(town, constants.DirRuntime, "jev", "conflict_files.jsonl")
}

// cachePairTown is a town whose two beads landed over disjoint files, with the
// repo its adapters read and the pair to label.
func cachePairTown(t *testing.T) (string, *linearRepo, Item) {
	t.Helper()
	town := t.TempDir()
	repo, sha := linearHistory([]map[string]string{
		{"base.txt": "base"},
		{"a.go": "a"},
		{"b.go": "b"},
	})
	writeLandings(t, town, sha, map[string]int{"gt-a": 1, "gt-b": 2})
	item, err := newConflictAdapter(town, nil).Parse(conflictLine(t, "gt-a", "gt-b", 0.5, 0.5, 1))
	if err != nil {
		t.Fatal(err)
	}
	return town, repo, item
}

// labelWithWarnings labels item on a, capturing the warnings a reports.
func labelWithWarnings(t *testing.T, a *conflictAdapter, item Item) (Labeling, []string) {
	t.Helper()
	var warned []string
	a.warn = func(format string, args ...any) { warned = append(warned, fmt.Sprintf(format, args...)) }
	got, err := a.Label(context.Background(), item)
	if err != nil {
		t.Fatalf("label: %v", err)
	}
	return got, warned
}

// TestConflictFilesCacheSecondRunMakesNoDiff: a second adapter over the same
// town reads a landing's changed files from the cache the first one wrote, so
// it runs no diff and labels the pair the same.
func TestConflictFilesCacheSecondRunMakesNoDiff(t *testing.T) {
	t.Parallel()
	town, repo, item := cachePairTown(t)
	first := &diffCounter{ConflictRepo: repo}
	want, err := newConflictAdapter(town, func() (ConflictRepo, error) { return first, nil }).Label(context.Background(), item)
	if err != nil {
		t.Fatalf("first label: %v", err)
	}
	if first.diffs == 0 {
		t.Fatal("the first run read no landing's files from git, so the test proves nothing")
	}
	if _, err := os.Stat(conflictFilesCachePath(town)); err != nil {
		t.Fatalf("the first run kept no cache at %s: %v", conflictFilesCachePath(town), err)
	}

	second := &diffCounter{ConflictRepo: repo}
	got, err := newConflictAdapter(town, func() (ConflictRepo, error) { return second, nil }).Label(context.Background(), item)
	if err != nil {
		t.Fatalf("second label: %v", err)
	}
	if second.diffs != 0 {
		t.Errorf("the second run made %d diff run(s), want the cache to answer them", second.diffs)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("second label = %+v, want %+v", got, want)
	}
}

// TestConflictFilesCacheFailuresDoNotChangeLabels: a cache hit opens no clone,
// and a cache that cannot be read, appended to or created is reported once
// while the pair is labeled from git as before.
func TestConflictFilesCacheFailuresDoNotChangeLabels(t *testing.T) {
	t.Parallel()
	want := Labeling{Labeled: true, Labels: map[QuestionID]bool{qSameFiles: false}, Rule: ruleConflictDisjointFiles}

	t.Run("a cache hit opens no clone", func(t *testing.T) {
		t.Parallel()
		town, repo, item := cachePairTown(t)
		if _, err := newConflictAdapter(town, func() (ConflictRepo, error) { return repo, nil }).Label(context.Background(), item); err != nil {
			t.Fatalf("first label: %v", err)
		}
		opened := 0
		a := newConflictAdapter(town, func() (ConflictRepo, error) { opened++; return repo, nil })
		got, warned := labelWithWarnings(t, a, item)
		if opened != 0 {
			t.Errorf("opened the clone %d time(s) for a cached landing, want 0", opened)
		}
		if len(warned) != 0 {
			t.Errorf("warnings = %q, want none", warned)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("label = %+v, want %+v", got, want)
		}
	})

	t.Run("an unreadable cache file", func(t *testing.T) {
		t.Parallel()
		town, repo, item := cachePairTown(t)
		path := conflictFilesCachePath(town)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("not json\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		got, warned := labelWithWarnings(t, newConflictAdapter(town, func() (ConflictRepo, error) { return repo, nil }), item)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("label = %+v, want %+v", got, want)
		}
		if len(warned) != 1 || !strings.Contains(warned[0], path) {
			t.Errorf("warnings = %q, want one naming %s", warned, path)
		}
	})

	t.Run("a Put that fails", func(t *testing.T) {
		t.Parallel()
		town, repo, item := cachePairTown(t)
		a := newConflictAdapter(town, func() (ConflictRepo, error) { return repo, nil })
		broken, err := openLandedFilesCacheOn(conflictFilesCachePath(town), landedFilesFS{
			lock:     func(string) (func() error, error) { return nil, errors.New("cache is read-only") },
			truncate: os.Truncate,
		})
		if err != nil {
			t.Fatal(err)
		}
		a.filesCache = broken
		got, warned := labelWithWarnings(t, a, item)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("label = %+v, want %+v", got, want)
		}
		if len(warned) != 1 || !strings.Contains(warned[0], "cache is read-only") {
			t.Errorf("warnings = %q, want one carrying the Put failure", warned)
		}
	})

	t.Run("a cache directory that cannot be made", func(t *testing.T) {
		t.Parallel()
		town, repo, item := cachePairTown(t)
		dir := filepath.Dir(conflictFilesCachePath(town))
		if err := os.WriteFile(dir, []byte("not a directory"), 0o644); err != nil {
			t.Fatal(err)
		}
		got, warned := labelWithWarnings(t, newConflictAdapter(town, func() (ConflictRepo, error) { return repo, nil }), item)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("label = %+v, want %+v", got, want)
		}
		if len(warned) != 1 || !strings.Contains(warned[0], dir) {
			t.Errorf("warnings = %q, want one naming %s", warned, dir)
		}
	})
}

// A read-only adapter reads and writes the same cache as a fetching one.
func TestConflictFilesCacheReadOnlyAdapterUsesIt(t *testing.T) {
	t.Parallel()
	town, repo, item := cachePairTown(t)
	if _, err := NewConflictReadOnly(town, func() (ConflictRepo, error) { return repo, nil }).Label(context.Background(), item); err != nil {
		t.Fatalf("read-only label: %v", err)
	}
	if _, err := os.Stat(conflictFilesCachePath(town)); err != nil {
		t.Fatalf("the read-only run kept no cache: %v", err)
	}
	second := &diffCounter{ConflictRepo: repo}
	if _, err := NewConflictReadOnly(town, func() (ConflictRepo, error) { return second, nil }).Label(context.Background(), item); err != nil {
		t.Fatalf("second read-only label: %v", err)
	}
	if second.diffs != 0 {
		t.Errorf("the second read-only run made %d diff run(s), want the cache to answer them", second.diffs)
	}
}

// stepClockForDetail moves a fixed step on every read, with no wall clock.
type stepClockForDetail struct {
	at   time.Time
	step time.Duration
}

func (c *stepClockForDetail) now() time.Time { c.at = c.at.Add(c.step); return c.at }

// failingSyncForDetail is a conflict repo whose Sync fails with err.
type failingSyncForDetail struct {
	ConflictRepo
	err error
}

func (r *failingSyncForDetail) Sync(context.Context) error { return r.err }

// TestConflictReadDetailCountsSyncAndDiffs: over an empty files cache the read
// reports its one sync and every git diff it ran, each taking one step.
func TestConflictReadDetailCountsSyncAndDiffs(t *testing.T) {
	t.Parallel()
	const step = 2 * time.Second
	town, repo, item := cachePairTown(t)
	diffs := &diffCounter{ConflictRepo: repo}
	syncs := &syncCounter{ConflictRepo: diffs}
	a := newConflictAdapter(town, func() (ConflictRepo, error) { return syncs, nil })
	a.now = (&stepClockForDetail{step: step}).now
	if _, err := a.Label(context.Background(), item); err != nil {
		t.Fatalf("label: %v", err)
	}
	if syncs.synced != 1 || diffs.diffs == 0 {
		t.Fatalf("synced %d time(s) and ran %d diff(s), want one sync and some diffs", syncs.synced, diffs.diffs)
	}
	want := fmt.Sprintf("sync %d in %s, diff %d in %s, cache hit 0", syncs.synced, step, diffs.diffs, time.Duration(diffs.diffs)*step)
	if got := a.ReadDetail(); got != want {
		t.Errorf("ReadDetail = %q, want %q", got, want)
	}
}

// TestConflictReadDetailCountsCacheHits: a second adapter over the same town
// answers every landing from the warm cache, so it syncs and diffs nothing and
// counts a cache hit per landing the first read diffed.
func TestConflictReadDetailCountsCacheHits(t *testing.T) {
	t.Parallel()
	town, repo, item := cachePairTown(t)
	first := newConflictAdapter(town, func() (ConflictRepo, error) { return &diffCounter{ConflictRepo: repo}, nil })
	first.now = (&stepClockForDetail{step: 2 * time.Second}).now
	if _, err := first.Label(context.Background(), item); err != nil {
		t.Fatalf("first label: %v", err)
	}
	if first.diffs == 0 {
		t.Fatal("the first read ran no diff, so the test proves nothing")
	}
	second := newConflictAdapter(town, func() (ConflictRepo, error) { return &diffCounter{ConflictRepo: repo}, nil })
	if _, err := second.Label(context.Background(), item); err != nil {
		t.Fatalf("second label: %v", err)
	}
	want := fmt.Sprintf("sync 0 in 0s, diff 0 in 0s, cache hit %d", first.diffs)
	if got := second.ReadDetail(); got != want {
		t.Errorf("ReadDetail = %q, want %q", got, want)
	}
}

// TestConflictReadDetailEdges: a fresh and a read-only adapter report a zero
// read before labeling, a Sync that fails is still counted and timed with its
// error returned, and both label the fixture disjoint as before.
func TestConflictReadDetailEdges(t *testing.T) {
	t.Parallel()
	const zero = "sync 0 in 0s, diff 0 in 0s, cache hit 0"
	disjoint := Labeling{Labeled: true, Labels: map[QuestionID]bool{qSameFiles: false}, Rule: ruleConflictDisjointFiles}
	for _, c := range []struct {
		name string
		open func(town string, repo ConflictRepo) Adapter
	}{
		{"fresh", func(town string, repo ConflictRepo) Adapter {
			return newConflictAdapter(town, func() (ConflictRepo, error) { return repo, nil })
		}},
		{"read-only", func(town string, repo ConflictRepo) Adapter {
			return NewConflictReadOnly(town, func() (ConflictRepo, error) { return repo, nil })
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town, repo, item := cachePairTown(t)
			a := c.open(town, repo).(*conflictAdapter)
			if got := a.ReadDetail(); got != zero {
				t.Errorf("ReadDetail before a read = %q, want %q", got, zero)
			}
			if got, err := a.Label(context.Background(), item); err != nil || !reflect.DeepEqual(got, disjoint) {
				t.Errorf("label = %+v, %v, want %+v", got, err, disjoint)
			}
		})
	}
	t.Run("failed sync", func(t *testing.T) {
		t.Parallel()
		town, repo, item := cachePairTown(t)
		boom := errors.New("clone unreachable")
		a := newConflictAdapter(town, func() (ConflictRepo, error) {
			return &failingSyncForDetail{ConflictRepo: repo, err: boom}, nil
		})
		a.now = (&stepClockForDetail{step: 2 * time.Second}).now
		if _, err := a.Label(context.Background(), item); !errors.Is(err, boom) {
			t.Fatalf("label = %v, want the Sync error", err)
		}
		if got, want := a.ReadDetail(), "sync 1 in 2s, diff 0 in 0s, cache hit 0"; got != want {
			t.Errorf("ReadDetail = %q, want %q", got, want)
		}
	})
}

func writeRawLandings(t *testing.T, town string, lines ...string) string {
	t.Helper()
	f, err := land.RigLandingsFile(town, conflict.RigName)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.Path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return f.Path
}
func TestConflictReadsTheLandingsFileOnce(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path := writeRawLandings(t, town, `{"bead":"gt-a","head":"c1"}`, `{"bead":"gt-b","head":"c2"}`)
	a := newConflictAdapter(town, nil)
	if rec, err := a.landingOf("gt-a"); err != nil || rec == nil {
		t.Fatalf("first lookup = %v, %v; want gt-a's record", rec, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if rec, err := a.landingOf("gt-b"); err != nil || rec == nil || rec.Head != "c2" {
		t.Fatalf("second lookup after removing the file = %v, %v; want gt-b at c2", rec, err)
	}
}

func TestConflictLandingIndexAnswersAsLatestForBead(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeRawLandings(t, town, `{"bead":"gt-a","head":"c1"}`, `{"bead":"gt-a","head":"c2"}`, `{"bead":"torn`, `{"bead":"gt-b","head":"c3"}`)
	a := newConflictAdapter(town, nil)
	for _, c := range []struct{ bead, head string }{{"gt-a", "c2"}, {"gt-b", "c3"}, {"gt-none", ""}} {
		rec, err := a.landingOf(c.bead)
		if err != nil || (c.head == "" && rec != nil) || (c.head != "" && (rec == nil || rec.Head != c.head)) {
			t.Errorf("landingOf(%s) = %+v, %v; want head %q, empty means nil", c.bead, rec, err, c.head)
		}
	}
	if rec, err := newConflictAdapter(t.TempDir(), nil).landingOf("gt-a"); err != nil || rec != nil {
		t.Errorf("missing landings file = %+v, %v; want nil, nil", rec, err)
	}
}

func TestConflictLandingIndexRefusesAnUnreadableFile(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path := writeRawLandings(t, town)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	a := newConflictAdapter(town, nil)
	for _, bead := range []string{"gt-a", "gt-b"} {
		rec, err := a.landingOf(bead)
		if err == nil || !strings.Contains(err.Error(), path) || rec != nil {
			t.Errorf("landingOf(%s) = %+v, %v; want an error naming %s", bead, rec, err, path)
		}
	}
}
