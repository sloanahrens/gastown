package beads

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// bdTrackerJSON is what bd prints for both show and comments. Show reads it as
// issues and Comments as comments, so one answer serves both reads.
const bdTrackerJSON = `[{"id":"gt-abc","title":"from bd","text":"from bd"}]`

// fakeTrackerStore answers Show and Comments; its nil embedded store panics on
// any other call.
type fakeTrackerStore struct{ TrackerStore }

func (fakeTrackerStore) Show(string) (*Issue, error) {
	return &Issue{ID: "gt-abc", Title: "from the tracker"}, nil
}

func (fakeTrackerStore) Comments(string) ([]Comment, error) {
	return []Comment{{IssueID: "gt-abc", Text: "from the tracker"}}, nil
}

var errTrackerOpen = errors.New("tracker opener refused")

// TestTrackerStoreRoutesShowAndComments: a tracker rig with an opener answers
// Show and Comments from the store and runs no bd, also when the town wrapper
// routes the id there. A Dolt rig, or a wrapper with no opener, runs bd. Every
// refusal returns its error and runs no bd.
func TestTrackerStoreRoutesShowAndComments(t *testing.T) {
	t.Parallel()
	openStore := func(string, string) (TrackerStore, error) { return fakeTrackerStore{}, nil }
	cases := []struct {
		name     string
		backend  string // the rig's route backend; "" is Dolt
		fromTown bool   // read through the town wrapper, so the id routes to the rig
		open     TrackerOpener
		wantBD   bool
		wantErr  bool
		wantIs   error
		want     string
	}{
		{name: "tracker rig answers from the store", backend: BackendTracker, open: openStore, want: "from the tracker"},
		{name: "town route hands the id to the store", backend: BackendTracker, fromTown: true, open: openStore, want: "from the tracker"},
		{name: "tracker rig with no opener runs bd", backend: BackendTracker, wantBD: true, want: "from bd"},
		{name: "Dolt rig runs bd despite an opener", open: openStore, wantBD: true, want: "from bd"},
		{name: "opener error is returned", backend: BackendTracker, open: func(string, string) (TrackerStore, error) { return nil, errTrackerOpen }, wantErr: true, wantIs: errTrackerOpen},
		{name: "opener with no store is refused", backend: BackendTracker, open: func(string, string) (TrackerStore, error) { return nil, nil }, wantErr: true},
		{name: "unknown route backend is returned", backend: "sqlite", open: openStore, wantErr: true},
	}
	reads := map[string]func(*Beads) (string, error){
		"Show": func(b *Beads) (string, error) {
			issue, err := b.Show("gt-abc")
			if err != nil {
				return "", err
			}
			return issue.Title, nil
		},
		"Comments": func(b *Beads) (string, error) {
			comments, err := b.Comments("gt-abc")
			if err != nil || len(comments) == 0 {
				return "", err
			}
			return comments[0].Text, nil
		},
	}
	for _, tc := range cases {
		for name, read := range reads {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				rigPath := trackerRouteTown(t, tc.backend)
				start := rigPath
				if tc.fromTown {
					start = filepath.Dir(rigPath)
				}
				r := newRecorder(func([]string) reply { return reply{stdout: bdTrackerJSON} })
				b := newBeads(beadsFields{workDir: start, isolated: true, exec: r.exec, trackerOpen: tc.open})

				got, err := read(b)
				if (err != nil) != tc.wantErr || (tc.wantIs != nil && !errors.Is(err, tc.wantIs)) {
					t.Fatalf("%s() error = %v, want a refusal %t wrapping %v", name, err, tc.wantErr, tc.wantIs)
				}
				if got != tc.want {
					t.Fatalf("%s() = %q, want %q", name, got, tc.want)
				}
				if calls := r.argvs(); (len(calls) > 0) != tc.wantBD {
					t.Fatalf("%s() ran bd %d time(s), want bd %t:\n%s", name, len(calls), tc.wantBD, strings.Join(calls, "\n"))
				}
			})
		}
	}
}
