package daemon

import (
	"bytes"
	"errors"
	"log"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

func TestTierSweepMarkFlakes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		prior   tierSweepState
		results map[string]tierSweepTierResult
		want    []string
	}{
		{"RED then GREEN at the same sha", tierSweepState{LastSHA: "new", Tiers: map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed, SHA: "new"}}}, map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen}}, []string{"race"}},
		{"RED at another sha", tierSweepState{LastSHA: "old", Tiers: map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed, SHA: "old"}}}, map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen}}, nil},
		{"prior GREEN", tierSweepState{LastSHA: "new", Tiers: map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen, SHA: "new"}}}, map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen}}, nil},
		{"RED carried forward from an earlier sha", tierSweepState{LastSHA: "new", Partial: true, Tiers: map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed, SHA: "old"}}}, map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen}}, nil},
		{"Partial prior record whose tier SHA is sha", tierSweepState{LastSHA: "new", Partial: true, Tiers: map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed, SHA: "new"}}}, map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen}}, []string{"race"}},
		{"tier missing from the prior record", tierSweepState{LastSHA: "new", Tiers: map[string]tierSweepTierResult{"lint": {Verdict: tierSweepRed, SHA: "new"}}}, map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen}}, nil},
		{"RED now", tierSweepState{LastSHA: "new", Tiers: map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed, SHA: "new"}}}, map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed}}, nil},
		{"two tiers sorted", tierSweepState{LastSHA: "new", Tiers: map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed, SHA: "new"}, "lint": {Verdict: tierSweepRed, SHA: "new"}, "unit": {Verdict: tierSweepRed, SHA: "new"}}}, map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen}, "lint": {Verdict: tierSweepGreen}, "unit": {Verdict: tierSweepRed}}, []string{"lint", "race"}},
	}
	for _, tc := range tests {
		before := maps.Clone(tc.results)
		if got := tierSweepMarkFlakes(tc.prior, "new", tc.results); !slices.Equal(got, tc.want) {
			t.Errorf("%s: flaked = %v, want %v", tc.name, got, tc.want)
		}
		if !reflect.DeepEqual(tc.results, before) {
			t.Errorf("%s: results changed to %v", tc.name, tc.results)
		}
	}
}

func TestTierSweepNoteFlakes(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123"
	prior := tierSweepState{LastSHA: sha, Tiers: map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed, SHA: sha}, "lint": {Verdict: tierSweepRed, SHA: sha}}}
	tests := []struct {
		name    string
		results map[string]tierSweepTierResult
		want    []string
		logs    string
	}{
		{"one flaked tier logs one line", map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen}}, []string{"race"}, "tier_sweep: gastown: race flaked at 0123456789ab: RED then GREEN on the same commit\n"},
		{"a tier that did not flake logs nothing", map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed}}, nil, ""},
		{"two flaked tiers log two lines", map[string]tierSweepTierResult{"race": {Verdict: tierSweepGreen}, "lint": {Verdict: tierSweepGreen}}, []string{"lint", "race"},
			"tier_sweep: gastown: lint flaked at 0123456789ab: RED then GREEN on the same commit\n" +
				"tier_sweep: gastown: race flaked at 0123456789ab: RED then GREEN on the same commit\n"},
	}
	for _, tc := range tests {
		var logs bytes.Buffer
		d := &Daemon{logger: log.New(&logs, "", 0)}
		if got := d.tierSweepNoteFlakes("gastown", sha, prior, tc.results); !slices.Equal(got, tc.want) {
			t.Errorf("%s: flaked = %v, want %v", tc.name, got, tc.want)
		}
		if logs.String() != tc.logs {
			t.Errorf("%s: log = %q, want %q", tc.name, logs.String(), tc.logs)
		}
	}
}

// flakeBeads is the store after a flake: List answers red-labeled beads, and Update moves labels.
type flakeBeads struct {
	tierSweepFakeBeads
	failComment, failUpdate bool
}

func (b *flakeBeads) AddComment(id, text string) error {
	if b.failComment {
		return errors.New("bd: comment refused")
	}
	return b.tierSweepFakeBeads.AddComment(id, text)
}

func (b *flakeBeads) Update(id string, opts beads.UpdateOptions) error {
	if b.failUpdate {
		return errors.New("bd: update refused")
	}
	for _, is := range b.open {
		if is.ID == id {
			is.Labels = slices.DeleteFunc(slices.Concat(is.Labels, opts.AddLabels), func(l string) bool { return slices.Contains(opts.RemoveLabels, l) })
		}
	}
	return b.tierSweepFakeBeads.Update(id, opts)
}

func (b *flakeBeads) List(opts beads.ListOptions) ([]*beads.Issue, error) {
	return slices.DeleteFunc(slices.Clone(b.open), func(is *beads.Issue) bool {
		return !slices.Contains(is.Labels, tierSweepRedLabel) || is.Status != opts.Status
	}), nil
}

func TestTierSweepRecordFlakes(t *testing.T) {
	t.Parallel()
	const rig, tier, name, sha = "gastown", "race", "./a", "0123456789abcdef0123"
	bead := func(status string) []*beads.Issue {
		return []*beads.Issue{{ID: "gt-red", Title: tierSweepBeadPrefix(rig, tier) + name, Status: status, Labels: []string{tierSweepRedLabel, tierSweepUnitLabel(rig, tier, name)}}}
	}
	tests := []struct {
		name         string
		bd           *flakeBeads
		flaked       []string
		wantComments int
		wantMove     bool
		logged       string
	}{
		{"open bead is commented and moved", &flakeBeads{tierSweepFakeBeads: tierSweepFakeBeads{open: bead("open")}}, []string{tier}, 1, true, ""},
		{"claimed bead is commented only", &flakeBeads{tierSweepFakeBeads: tierSweepFakeBeads{open: bead("in_progress")}}, []string{tier}, 1, false, ""},
		{"no open bead calls nothing", &flakeBeads{}, []string{tier}, 0, false, ""},
		{"no flaked names calls nothing", &flakeBeads{tierSweepFakeBeads: tierSweepFakeBeads{open: bead("open")}}, nil, 0, false, ""},
		{"refused comment is logged and the move goes on", &flakeBeads{failComment: true, tierSweepFakeBeads: tierSweepFakeBeads{open: bead("open")}}, []string{tier}, 0, true, "commenting on gt-red"},
		{"refused move is logged", &flakeBeads{failUpdate: true, tierSweepFakeBeads: tierSweepFakeBeads{open: bead("open")}}, []string{tier}, 1, false, "moving gt-red"},
	}
	for _, tc := range tests {
		var logs bytes.Buffer
		d := &Daemon{logger: log.New(&logs, "", 0)}
		d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return tc.bd }
		d.tierSweepRecordFlakes(rig, sha, tc.flaked)
		got, moved := tc.bd.updated["gt-red"]
		if len(tc.bd.comments) != tc.wantComments || moved != tc.wantMove || !strings.Contains(logs.String(), tc.logged) {
			t.Errorf("%s: comments = %q, moved = %v, log = %q; want %d comments, moved = %v, a log naming %q", tc.name, tc.bd.comments, moved, logs.String(), tc.wantComments, tc.wantMove, tc.logged)
		}
		if len(tc.bd.comments) == 1 && !strings.HasPrefix(tc.bd.comments[0], "gt-red: flake: the race tier was RED at 01234567 ") {
			t.Errorf("%s: comment = %q, want the flake line", tc.name, tc.bd.comments[0])
		}
		if moved && !(slices.Equal(got.AddLabels, []string{tierSweepFlakeLabel}) && slices.Equal(got.RemoveLabels, []string{tierSweepRedLabel})) {
			t.Errorf("%s: update = %+v, want the flake label added and the red label removed", tc.name, got)
		}
	}

	// The proof: a flake's move keeps the GREEN close off the bead.
	green := map[string]tierSweepTierResult{tier: {Verdict: tierSweepGreen}}
	d := &Daemon{logger: log.New(&bytes.Buffer{}, "", 0)}
	flaked := &flakeBeads{tierSweepFakeBeads: tierSweepFakeBeads{open: bead("open")}}
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return flaked }
	d.tierSweepRecordFlakes(rig, sha, []string{tier})
	d.tierSweepRecordBeads(rig, sha, green)
	plain := &flakeBeads{tierSweepFakeBeads: tierSweepFakeBeads{open: bead("open")}}
	d.tierSweepSeams.beads = func(string) tierSweepBeadStore { return plain }
	d.tierSweepRecordBeads(rig, sha, green)
	if len(flaked.closed) != 0 || len(plain.closed) != 1 {
		t.Errorf("a flaked tier: closed = %q, want none; a tier that did not flake: closed = %q, want its bead closed", flaked.closed, plain.closed)
	}
}
