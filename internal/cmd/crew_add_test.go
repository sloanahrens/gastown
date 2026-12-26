package cmd

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/crew"
)

// recordingCrewAddStore records the agent-bead writes a run makes. The crew
// agent bead is retired (gt-tzyzb1), so each recorded call is a regression.
type recordingCrewAddStore struct {
	*beadsfake.Fake
	calls []string
}

func (s *recordingCrewAddStore) Create(opts beads.CreateOptions) (*beads.Issue, error) {
	s.calls = append(s.calls, "create")
	return s.Fake.Create(opts)
}

func (s *recordingCrewAddStore) Update(id string, opts beads.UpdateOptions) error {
	s.calls = append(s.calls, "update "+id)
	return s.Fake.Update(id, opts)
}

// TestAgentBeadRetireCrewAddNoBead: `gt crew add` creates each workspace and
// never touches the agent-bead store. The retired path wrote a crew bead
// through upsertCrewAgentBead, which called Create; the recording store would
// log that call and fail here.
func TestAgentBeadRetireCrewAddNoBead(t *testing.T) {
	t.Parallel()
	neo := &crew.CrewWorker{Name: "neo", Rig: "bti_ops_match", ClonePath: "/town/bti_ops_match/crew/neo", Branch: "main"}
	cases := []struct {
		name            string
		add             func(string, bool) (*crew.CrewWorker, error)
		created, failed []string
		last            *crew.CrewWorker
	}{
		{"creates the workspace", func(string, bool) (*crew.CrewWorker, error) { return neo, nil }, []string{"neo"}, nil, neo},
		{"skips an existing workspace", func(string, bool) (*crew.CrewWorker, error) { return nil, crew.ErrCrewExists }, nil, []string{"neo (exists)"}, nil},
		{"reports a failed add", func(string, bool) (*crew.CrewWorker, error) { return nil, errors.New("clone failed") }, nil, []string{"neo"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := &recordingCrewAddStore{Fake: beadsfake.New()}
			created, failed, last := (crewAddRun{add: tc.add, bd: store}).addAll("bti_ops_match", false, []string{"neo"})
			if !slices.Equal(created, tc.created) || !slices.Equal(failed, tc.failed) {
				t.Fatalf("created = %v failed = %v, want %v and %v", created, failed, tc.created, tc.failed)
			}
			if (last == nil) != (tc.last == nil) || (last != nil && last.ClonePath != tc.last.ClonePath) {
				t.Fatalf("last worker = %+v, want %+v", last, tc.last)
			}
			if len(store.calls) != 0 {
				t.Fatalf("crew add called the agent-bead store: %v", store.calls)
			}
		})
	}
}

// TestCrewAddSaysThePodHoldsTheClone: a crew add through the Mac wrapper
// leaves the workspace in the daemon pod, so the summary says so and drops the
// cd hint that names a path absent on the Mac; an unwrapped run keeps the hint
// (gt-52yuml).
func TestCrewAddSaysThePodHoldsTheClone(t *testing.T) {
	t.Parallel()
	neo := &crew.CrewWorker{Name: "neo", Rig: "mango", ClonePath: "/town/mango/crew/neo", Branch: "main"}
	cases := []struct {
		name        string
		wrapped     bool
		wantPod     bool
		wantStartCD bool
	}{
		{"wrapped names the pod and omits the cd hint", true, true, false},
		{"unwrapped keeps the cd hint", false, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			printCrewAddSummary(&out, []string{"neo"}, nil, neo, tc.wrapped)
			got := out.String()
			pod := strings.Contains(got, "daemon pod") &&
				strings.Contains(got, "plain git clone") &&
				strings.Contains(got, "docs/daemon-container.md")
			startCD := strings.Contains(got, "Start working with: cd /town/mango/crew/neo")
			if pod != tc.wantPod || startCD != tc.wantStartCD {
				t.Errorf("summary pod = %v startCD = %v, want pod = %v startCD = %v; output:\n%s",
					pod, startCD, tc.wantPod, tc.wantStartCD, got)
			}
		})
	}
}
