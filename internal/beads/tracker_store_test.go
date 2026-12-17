package beads

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// bdTrackerJSON is the bd answer for every read; its issue is open, so GetAssignedIssue keeps it.
const bdTrackerJSON = `[{"id":"gt-abc","title":"from bd","text":"from bd","status":"open"}]`

// errTrackerFilter is the refusal the fake tracker gives a filter it cannot serve.
var errTrackerFilter = errors.New("tracker refuses the notes filter")

// trackerIssue is the one issue the fake tracker holds.
func trackerIssue() *Issue {
	return &Issue{ID: "gt-abc", Title: "from the tracker", Status: "open"}
}

// trackerList is the answer to a list read: the one tracker issue.
func trackerList() ([]*Issue, error) { return []*Issue{trackerIssue()}, nil }

// fakeTrackerStore answers the reads in this file; its nil embedded store
// panics on any other call. List refuses a notes filter.
type fakeTrackerStore struct{ TrackerStore }

func (fakeTrackerStore) Show(string) (*Issue, error) { return trackerIssue(), nil }

func (fakeTrackerStore) Comments(string) ([]Comment, error) {
	return []Comment{{IssueID: "gt-abc", Text: "from the tracker"}}, nil
}

func (fakeTrackerStore) List(opts ListOptions) ([]*Issue, error) {
	if opts.NotesContains != "" {
		return nil, errTrackerFilter
	}
	return trackerList()
}

func (fakeTrackerStore) ListByAssignee(string) ([]*Issue, error) { return trackerList() }

func (fakeTrackerStore) GetAssignedIssue(string) (*Issue, error) { return trackerIssue(), nil }

func (fakeTrackerStore) ListIssueStatuses(...IssueStatus) ([]*Issue, error) { return trackerList() }

func (fakeTrackerStore) ListAssignedIssueStatuses(string, ...IssueStatus) ([]*Issue, error) {
	return trackerList()
}

func (fakeTrackerStore) Ready() ([]*Issue, error) { return trackerList() }

func (fakeTrackerStore) ReadyAll() ([]*Issue, error) { return trackerList() }

func (fakeTrackerStore) ReadyFiltered(ReadyOptions) ([]*Issue, error) { return trackerList() }

func (fakeTrackerStore) Blocked() ([]*Issue, error) { return trackerList() }

func (fakeTrackerStore) ShowText(string, []string) (string, error) { return "from the tracker", nil }

func (fakeTrackerStore) ShowMultiple([]string) (map[string]*Issue, error) {
	return map[string]*Issue{"gt-abc": trackerIssue()}, nil
}

func (fakeTrackerStore) Children(string) ([]*Issue, error) { return trackerList() }

func (fakeTrackerStore) ChildrenOf(...string) (map[string][]*Issue, error) {
	return map[string][]*Issue{"gt-abc": {trackerIssue()}}, nil
}

func (fakeTrackerStore) DepList(string, string) ([]IssueDep, error) { return trackerDeps(), nil }

func (fakeTrackerStore) DepListUp(string, string) ([]IssueDep, error) { return trackerDeps(), nil }

// trackerDeps is the one dependency edge the fake tracker holds.
func trackerDeps() []IssueDep { return []IssueDep{{ID: "gt-abc", Title: "from the tracker"}} }

var errTrackerOpen = errors.New("tracker opener refused")

// errTrackerBlocked is the refusal a tracker store gives a blocked read.
var errTrackerBlocked = errors.New("tracker refuses the blocked read")

// refusingBlockedStore is a tracker store whose blocked read refuses.
type refusingBlockedStore struct{ TrackerStore }

func (refusingBlockedStore) Blocked() ([]*Issue, error) { return nil, errTrackerBlocked }

// errTrackerReady is the refusal a tracker store gives a ready read.
var errTrackerReady = errors.New("tracker refuses the ready read")

// refusingReadyStore is a tracker store whose ready reads all refuse.
type refusingReadyStore struct{ TrackerStore }

func (refusingReadyStore) Ready() ([]*Issue, error) { return nil, errTrackerReady }

func (refusingReadyStore) ReadyAll() ([]*Issue, error) { return nil, errTrackerReady }

func (refusingReadyStore) ReadyFiltered(ReadyOptions) ([]*Issue, error) { return nil, errTrackerReady }

// firstTitle is the first issue's title; an empty answer reads as "", which no case wants.
func firstTitle(issues []*Issue, err error) (string, error) {
	if err != nil || len(issues) == 0 {
		return "", err
	}
	return issues[0].Title, nil
}

// TestTrackerStoreRoutesReads: a tracker rig with an opener answers each read from
// the store and runs no bd; only the id reads route from the town wrapper. A Dolt
// rig or a wrapper with no opener runs bd, and each refusal returns its error.
func TestTrackerStoreRoutesReads(t *testing.T) {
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
		"List":           func(b *Beads) (string, error) { return firstTitle(b.List(ListOptions{Status: "all"})) },
		"ListByAssignee": func(b *Beads) (string, error) { return firstTitle(b.ListByAssignee("gastown/polecats/toast")) },
		"GetAssignedIssue": func(b *Beads) (string, error) {
			issue, err := b.GetAssignedIssue("gastown/polecats/toast")
			if err != nil || issue == nil {
				return "", err
			}
			return issue.Title, nil
		},
		"ListIssueStatuses": func(b *Beads) (string, error) { return firstTitle(b.ListIssueStatuses(StatusOpen)) },
		"ListAssignedIssueStatuses": func(b *Beads) (string, error) {
			return firstTitle(b.ListAssignedIssueStatuses("gastown/polecats/toast", StatusOpen))
		},
		"Ready":         func(b *Beads) (string, error) { return firstTitle(b.Ready()) },
		"ReadyAll":      func(b *Beads) (string, error) { return firstTitle(b.ReadyAll()) },
		"ReadyFiltered": func(b *Beads) (string, error) { return firstTitle(b.ReadyFiltered(ReadyOptions{Limit: 1})) },
		"Blocked":       func(b *Beads) (string, error) { return firstTitle(b.Blocked()) },
	}
	// byID reads route by the issue id, so only they reach the rig from the town.
	byID := map[string]bool{"Show": true, "Comments": true}
	for _, tc := range cases {
		for name, read := range reads {
			if tc.fromTown && !byID[name] {
				continue
			}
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

// TestTrackerStoreListKeepsFilters: a filter the tracker refuses comes back as
// its error, so List returns no issues and runs no bd. The filter must reach
// the store as written: a List that dropped it would get the tracker's issue.
func TestTrackerStoreListKeepsFilters(t *testing.T) {
	t.Parallel()
	rigPath := trackerRouteTown(t, BackendTracker)
	r := newRecorder(func([]string) reply { return reply{stdout: bdTrackerJSON} })
	open := func(string, string) (TrackerStore, error) { return fakeTrackerStore{}, nil }
	b := newBeads(beadsFields{workDir: rigPath, isolated: true, exec: r.exec, trackerOpen: open})

	issues, err := b.List(ListOptions{NotesContains: "needle"})
	if !errors.Is(err, errTrackerFilter) || issues != nil {
		t.Fatalf("List() = %d issue(s), error %v; want no issues and the tracker's refusal %v", len(issues), err, errTrackerFilter)
	}
	if calls := r.argvs(); len(calls) != 0 {
		t.Fatalf("List() ran bd %d time(s), want none:\n%s", len(calls), strings.Join(calls, "\n"))
	}
}

// TestTrackerStoreReadyReturnsStoreErrors: a tracker store that refuses a ready
// read returns its error from each ready method, with no issues and no bd run.
func TestTrackerStoreReadyReturnsStoreErrors(t *testing.T) {
	t.Parallel()
	reads := map[string]func(*Beads) ([]*Issue, error){
		"Ready":         func(b *Beads) ([]*Issue, error) { return b.Ready() },
		"ReadyAll":      func(b *Beads) ([]*Issue, error) { return b.ReadyAll() },
		"ReadyFiltered": func(b *Beads) ([]*Issue, error) { return b.ReadyFiltered(ReadyOptions{Limit: 1}) },
	}
	for name, read := range reads {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rigPath := trackerRouteTown(t, BackendTracker)
			r := newRecorder(func([]string) reply { return reply{stdout: bdTrackerJSON} })
			open := func(string, string) (TrackerStore, error) { return refusingReadyStore{}, nil }
			b := newBeads(beadsFields{workDir: rigPath, isolated: true, exec: r.exec, trackerOpen: open})

			issues, err := read(b)
			if !errors.Is(err, errTrackerReady) || issues != nil {
				t.Fatalf("%s() = %d issue(s), error %v; want no issues and the store's refusal %v", name, len(issues), err, errTrackerReady)
			}
			if calls := r.argvs(); len(calls) != 0 {
				t.Fatalf("%s() ran bd %d time(s), want none:\n%s", name, len(calls), strings.Join(calls, "\n"))
			}
		})
	}
}

// TestTrackerStoreBlockedReturnsStoreError: a tracker store that refuses the
// blocked read returns its error with no issues and no bd run.
func TestTrackerStoreBlockedReturnsStoreError(t *testing.T) {
	t.Parallel()
	rigPath := trackerRouteTown(t, BackendTracker)
	r := newRecorder(func([]string) reply { return reply{stdout: bdTrackerJSON} })
	open := func(string, string) (TrackerStore, error) { return refusingBlockedStore{}, nil }
	b := newBeads(beadsFields{workDir: rigPath, isolated: true, exec: r.exec, trackerOpen: open})

	issues, err := b.Blocked()
	if !errors.Is(err, errTrackerBlocked) || issues != nil {
		t.Fatalf("Blocked() = %d issue(s), error %v; want no issues and the store's refusal %v", len(issues), err, errTrackerBlocked)
	}
	if calls := r.argvs(); len(calls) != 0 {
		t.Fatalf("Blocked() ran bd %d time(s), want none:\n%s", len(calls), strings.Join(calls, "\n"))
	}
}

// bdChildrenJSON is the bd answer to a children read: one child list, keyed by the parent.
const bdChildrenJSON = `{"gt-abc":[{"id":"gt-abc","title":"from bd","status":"open"}],"schema_version":1}`

// bdDepJSON is the bd answer to a dependency read: one edge.
const bdDepJSON = `[{"id":"gt-abc","title":"from bd"}]`

// trackerReadBD answers bd for the reads in TestTrackerStoreRoutesMultiIDAndDependencyReads,
// keyed by the flags bd is run with; a plain show is its prose.
func trackerReadBD(args []string) reply {
	switch {
	case slices.Contains(args, "--children"):
		return reply{stdout: bdChildrenJSON}
	case slices.Contains(args, "dep"):
		return reply{stdout: bdDepJSON}
	case slices.Contains(args, "--json"):
		return reply{stdout: bdTrackerJSON}
	}
	return reply{stdout: "from bd"}
}

// firstDepTitle is the first edge's title; an empty answer reads as "".
func firstDepTitle(deps []IssueDep, err error) (string, error) {
	if err != nil || len(deps) == 0 {
		return "", err
	}
	return deps[0].Title, nil
}

// TestTrackerStoreRoutesMultiIDAndDependencyReads: on a tracker rig the multi-id,
// children and dependency reads answer from the store and run no bd; an id read
// from the town routes to the rig first. A Dolt rig runs bd, and an opener error
// is returned with no bd run.
func TestTrackerStoreRoutesMultiIDAndDependencyReads(t *testing.T) {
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
	}
	reads := map[string]func(*Beads) (string, error){
		"ShowMultiple": func(b *Beads) (string, error) {
			issues, err := b.ShowMultiple([]string{"gt-abc"})
			if err != nil || issues["gt-abc"] == nil {
				return "", err
			}
			return issues["gt-abc"].Title, nil
		},
		"ShowText": func(b *Beads) (string, error) {
			text, err := b.ShowText("gt-abc", nil)
			return strings.TrimSpace(text), err
		},
		"Children": func(b *Beads) (string, error) { return firstTitle(b.Children("gt-abc")) },
		"ChildrenOf": func(b *Beads) (string, error) {
			children, err := b.ChildrenOf("gt-abc")
			return firstTitle(children["gt-abc"], err)
		},
		"DepList":   func(b *Beads) (string, error) { return firstDepTitle(b.DepList("gt-abc", "")) },
		"DepListUp": func(b *Beads) (string, error) { return firstDepTitle(b.DepListUp("gt-abc", "")) },
	}
	// byID reads route by the issue id, so only they reach the rig from the town;
	// dependency reads do not route.
	byID := map[string]bool{"ShowMultiple": true, "ShowText": true, "Children": true, "ChildrenOf": true}
	for _, tc := range cases {
		for name, read := range reads {
			if tc.fromTown && !byID[name] {
				continue
			}
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				rigPath := trackerRouteTown(t, tc.backend)
				start := rigPath
				if tc.fromTown {
					start = filepath.Dir(rigPath)
				}
				r := newRecorder(trackerReadBD)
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
