package beads

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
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
type fakeTrackerStore struct {
	TrackerStore
	readyCalls *[]ReadyOptions
}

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

func (s fakeTrackerStore) ReadyFiltered(o ReadyOptions) ([]*Issue, error) {
	if s.readyCalls != nil {
		*s.readyCalls = append(*s.readyCalls, o)
	}
	return trackerList()
}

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

// trackerCaller is the wrapper a row calls through: the rig's own wrapper, or,
// when town is set, a plain wrapper in the town above the rig. The plain wrapper
// has no BEADS_DIR in its env, so it decides each call by the ids the call names.
func trackerCaller(rigPath string, town bool, open TrackerOpener, r *recorder) *Beads {
	if !town {
		return newBeads(beadsFields{workDir: rigPath, isolated: true, exec: r.exec, trackerOpen: open})
	}
	b := NewPlain(filepath.Dir(rigPath), nil, WithTrackerOpener(open))
	b.exec = r.exec
	return b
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
				r := newRecorder(func([]string) reply { return reply{stdout: bdTrackerJSON} })
				b := trackerCaller(rigPath, tc.fromTown, tc.open, r)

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

// TestReadyDispatchableOnATrackerRig: a tracker rig answers from ReadyFiltered with the exclusions, an opener error is returned, a Dolt rig runs bd.
func TestReadyDispatchableOnATrackerRig(t *testing.T) {
	t.Parallel()
	want := ReadyOptions{ExcludeLabels: constants.NonDispatchableBeadLabels, ExcludeTypes: append([]string{constants.EpicBeadType}, constants.NonDispatchableBeadTypes...)}
	cases := []struct {
		name, backend, wantTitle string
		openErr, wantErr         error
		wantStore, wantBD        bool
	}{
		{name: "tracker rig answers from the store", backend: BackendTracker, wantStore: true, wantTitle: "from the tracker"},
		{name: "opener error is returned", backend: BackendTracker, openErr: errTrackerOpen, wantErr: errTrackerOpen},
		{name: "Dolt rig runs bd", wantBD: true, wantTitle: "from bd"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRecorder(func([]string) reply { return reply{stdout: bdTrackerJSON} })
			var calls []ReadyOptions
			open := func(string, string) (TrackerStore, error) {
				if tc.openErr != nil {
					return nil, tc.openErr
				}
				return fakeTrackerStore{readyCalls: &calls}, nil
			}
			b := New(trackerRouteTown(t, tc.backend), WithTrackerOpener(open))
			b.exec = r.exec
			if issues, err := ReadyDispatchable(b); !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && (len(issues) != 1 || issues[0].Title != tc.wantTitle)) || (len(calls) != 0) != tc.wantStore || (tc.wantStore && (len(calls) != 1 || !slices.Equal(calls[0].ExcludeLabels, want.ExcludeLabels) || !slices.Equal(calls[0].ExcludeTypes, want.ExcludeTypes) || calls[0].Unassigned || calls[0].Limit != 0)) {
				t.Fatalf("ReadyDispatchable() issues=%v err=%v store calls=%+v; want issues titled %q, err %v, store=%t with %+v", issues, err, calls, tc.wantTitle, tc.wantErr, tc.wantStore, want)
			}
			if bdCalls := r.argvs(); (len(bdCalls) != 0) != tc.wantBD || (tc.wantBD && len(bdCalls) != 1) {
				t.Fatalf("ReadyDispatchable() ran bd %d time(s), want bd %t:\n%s", len(bdCalls), tc.wantBD, strings.Join(bdCalls, "\n"))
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

var errTrackerWrite = errors.New("tracker refuses the write")

// trackerWriteStore records each write's name in calls and returns refuse.
type trackerWriteStore struct {
	TrackerStore
	calls  *[]string
	seen   *CreateOptions
	refuse error
}

func (s trackerWriteStore) Create(opts CreateOptions) (*Issue, error) {
	*s.calls = append(*s.calls, "Create")
	if s.seen != nil {
		*s.seen = opts
	}
	if s.refuse != nil {
		return nil, s.refuse
	}
	return &Issue{ID: "gt-new", Title: opts.Title, Status: "open"}, nil
}

func (s trackerWriteStore) Update(string, UpdateOptions) error {
	*s.calls = append(*s.calls, "Update")
	return s.refuse
}

func (s trackerWriteStore) DeleteIssues(...string) error {
	*s.calls = append(*s.calls, "DeleteIssues")
	return s.refuse
}

// bdCreateJSON is the bd answer to a create: the issue it made.
const bdCreateJSON = `{"id":"gt-new","title":"from bd","status":"open"}`

// TestTrackerStoreWritesGoToStore: on a tracker rig Create, Update and DeleteIssues
// reach the store and run no bd; a Dolt rig runs bd. Update and DeleteIssues also
// reach it from a plain wrapper in the town, which decides them by their id. An
// opener or store error is returned, with no bd run.
func TestTrackerStoreWritesGoToStore(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		backend   string // the rig's route backend; "" is Dolt
		openErr   error  // what the opener refuses with, instead of a store
		refuse    error  // what the store's writes return
		wantStore bool   // the write reaches the store
		fromTown  bool   // the call runs through a plain wrapper in the town
		wantBD    bool
		wantErr   error
	}{
		{name: "tracker rig writes to the store", backend: BackendTracker, wantStore: true},
		{name: "town route hands the id to the store", backend: BackendTracker, fromTown: true, wantStore: true},
		{name: "Dolt rig runs bd", wantBD: true},
		{name: "opener error is returned", backend: BackendTracker, openErr: errTrackerOpen, wantErr: errTrackerOpen},
		{name: "store error is returned", backend: BackendTracker, refuse: errTrackerWrite, wantStore: true, wantErr: errTrackerWrite},
	}
	writes := map[string]func(*Beads) error{
		"Create":       func(b *Beads) error { _, err := b.Create(CreateOptions{Title: "new work"}); return err },
		"Update":       func(b *Beads) error { title := "renamed"; return b.Update("gt-abc", UpdateOptions{Title: &title}) },
		"DeleteIssues": func(b *Beads) error { return b.DeleteIssues("gt-abc") },
	}
	// byID is every write that names an id, so each one also runs from the town.
	byID := map[string]bool{"Update": true, "DeleteIssues": true}
	for name, write := range writes {
		for _, tc := range cases {
			if tc.fromTown && !byID[name] {
				continue
			}
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				rigPath := trackerRouteTown(t, tc.backend)
				var calls []string
				open := func(string, string) (TrackerStore, error) {
					if tc.openErr != nil {
						return nil, tc.openErr
					}
					return trackerWriteStore{calls: &calls, refuse: tc.refuse}, nil
				}
				r := newRecorder(func([]string) reply { return reply{stdout: bdCreateJSON} })
				b := trackerCaller(rigPath, tc.fromTown, open, r)

				if err := write(b); !errors.Is(err, tc.wantErr) {
					t.Fatalf("%s() error = %v, want %v", name, err, tc.wantErr)
				}
				var wantCalls []string
				if tc.wantStore {
					wantCalls = []string{name}
				}
				if !slices.Equal(calls, wantCalls) {
					t.Fatalf("%s() reached the store %v, want %v", name, calls, wantCalls)
				}
				if bdCalls := r.argvs(); (len(bdCalls) > 0) != tc.wantBD {
					t.Fatalf("%s() ran bd %d time(s), want bd %t:\n%s", name, len(bdCalls), tc.wantBD, strings.Join(bdCalls, "\n"))
				}
			})
		}
	}
}

// TestTrackerStoreCreateClearsActor: a Create that names an actor succeeds on the
// store path with the actor cleared, and runs no bd.
func TestTrackerStoreCreateClearsActor(t *testing.T) {
	t.Parallel()
	rigPath := trackerRouteTown(t, BackendTracker)
	var seen CreateOptions
	open := func(string, string) (TrackerStore, error) {
		return trackerWriteStore{calls: new([]string), seen: &seen}, nil
	}
	r := newRecorder(func([]string) reply { return reply{stdout: bdCreateJSON} })
	b := newBeads(beadsFields{workDir: rigPath, isolated: true, exec: r.exec, trackerOpen: open})

	if _, err := b.Create(CreateOptions{Title: "new work", Actor: "gastown/patrol"}); err != nil {
		t.Fatalf("Create() error = %v, want the store's issue", err)
	}
	if seen.Actor != "" {
		t.Fatalf("store got Actor %q, want it cleared", seen.Actor)
	}
	if bdCalls := r.argvs(); len(bdCalls) != 0 {
		t.Fatalf("Create() ran bd %d time(s), want none:\n%s", len(bdCalls), strings.Join(bdCalls, "\n"))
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
	// byID is every read that names an id, so each one also runs from the town.
	byID := map[string]bool{"ShowMultiple": true, "ShowText": true, "Children": true, "ChildrenOf": true, "DepList": true, "DepListUp": true}
	for _, tc := range cases {
		for name, read := range reads {
			if tc.fromTown && !byID[name] {
				continue
			}
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				rigPath := trackerRouteTown(t, tc.backend)
				r := newRecorder(trackerReadBD)
				b := trackerCaller(rigPath, tc.fromTown, tc.open, r)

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

var errTrackerClose = errors.New("tracker refuses the close or release")

// trackerCloseStore records each close and release in calls and returns refuse.
type trackerCloseStore struct {
	TrackerStore
	calls  *[]string
	refuse error
}

func (s trackerCloseStore) Close(...string) error {
	*s.calls = append(*s.calls, "Close")
	return s.refuse
}

func (s trackerCloseStore) CloseWithReason(string, ...string) error {
	*s.calls = append(*s.calls, "CloseWithReason")
	return s.refuse
}

func (s trackerCloseStore) ForceCloseWithReason(string, ...string) error {
	*s.calls = append(*s.calls, "ForceCloseWithReason")
	return s.refuse
}

func (s trackerCloseStore) Release(string) error {
	*s.calls = append(*s.calls, "Release")
	return s.refuse
}

func (s trackerCloseStore) TransferIfAssignee(string, string, string, string) (bool, error) {
	*s.calls = append(*s.calls, "TransferIfAssignee")
	return s.refuse == nil, s.refuse
}

// TestTrackerStoreClosesAndReleasesGoToStore: on a tracker rig each close and
// release reaches the store as the variant its method names, and runs no bd; a
// Dolt rig runs bd. A plain wrapper in the town, which decides each by its id,
// reaches the store the same way. An opener or store error is returned, with no
// bd run.
func TestTrackerStoreClosesAndReleasesGoToStore(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		backend   string // the rig's route backend; "" is Dolt
		openErr   error  // what the opener refuses with, instead of a store
		refuse    error  // what the store's closes and releases return
		wantStore bool   // the call reaches the store
		fromTown  bool   // the call runs through a plain wrapper in the town
		wantBD    bool
		wantErr   error
	}{
		{name: "tracker rig writes to the store", backend: BackendTracker, wantStore: true},
		{name: "town route hands the id to the store", backend: BackendTracker, fromTown: true, wantStore: true},
		{name: "Dolt rig runs bd", wantBD: true},
		{name: "opener error is returned", backend: BackendTracker, openErr: errTrackerOpen, wantErr: errTrackerOpen},
		{name: "store error is returned", backend: BackendTracker, refuse: errTrackerClose, wantStore: true, wantErr: errTrackerClose},
	}
	// store is the store call each method makes: ReleaseIfAssignee is a TransferIfAssignee.
	writes := []struct {
		method string
		store  string
		run    func(*Beads) error
	}{
		{"Close", "Close", func(b *Beads) error { return b.Close("gt-abc") }},
		{"CloseWithReason", "CloseWithReason", func(b *Beads) error { return b.CloseWithReason("done", "gt-abc") }},
		{"ForceCloseWithReason", "ForceCloseWithReason", func(b *Beads) error { return b.ForceCloseWithReason("done", "gt-abc") }},
		{"Release", "Release", func(b *Beads) error { return b.Release("gt-abc") }},
		{"ReleaseIfAssignee", "TransferIfAssignee", func(b *Beads) error {
			_, err := b.ReleaseIfAssignee("gt-abc", "gastown/polecats/toast")
			return err
		}},
		{"TransferIfAssignee", "TransferIfAssignee", func(b *Beads) error {
			_, err := b.TransferIfAssignee("gt-abc", "gastown/polecats/toast", "open", "")
			return err
		}},
	}
	for _, w := range writes {
		for _, tc := range cases {
			t.Run(tc.name+"/"+w.method, func(t *testing.T) {
				t.Parallel()
				rigPath := trackerRouteTown(t, tc.backend)
				var calls []string
				open := func(string, string) (TrackerStore, error) {
					if tc.openErr != nil {
						return nil, tc.openErr
					}
					return trackerCloseStore{calls: &calls, refuse: tc.refuse}, nil
				}
				r := newRecorder(func([]string) reply { return reply{stdout: bdCreateJSON} })
				b := trackerCaller(rigPath, tc.fromTown, open, r)

				if err := w.run(b); !errors.Is(err, tc.wantErr) {
					t.Fatalf("%s() error = %v, want %v", w.method, err, tc.wantErr)
				}
				var wantCalls []string
				if tc.wantStore {
					wantCalls = []string{w.store}
				}
				if !slices.Equal(calls, wantCalls) {
					t.Fatalf("%s() reached the store %v, want %v", w.method, calls, wantCalls)
				}
				if bdCalls := r.argvs(); (len(bdCalls) > 0) != tc.wantBD {
					t.Fatalf("%s() ran bd %d time(s), want bd %t:\n%s", w.method, len(bdCalls), tc.wantBD, strings.Join(bdCalls, "\n"))
				}
			})
		}
	}
}

// TestTrackerStorePartialCloseReachesCaller: a batch the store closes in part
// reaches the caller as its *PartialCloseError, with the same closed and
// not-closed ids, from the rig wrapper and from the town wrapper's routed merge.
// Each run makes no bd call.
func TestTrackerStorePartialCloseReachesCaller(t *testing.T) {
	t.Parallel()
	partial := &PartialCloseError{Closed: []string{"gt-a"}, NotClosed: []string{"gt-b", "gt-c"}}
	closes := []struct {
		method string
		run    func(*Beads) error
	}{
		{"Close", func(b *Beads) error { return b.Close("gt-a", "gt-b", "gt-c") }},
		{"CloseWithReason", func(b *Beads) error { return b.CloseWithReason("done", "gt-a", "gt-b", "gt-c") }},
		{"ForceCloseWithReason", func(b *Beads) error { return b.ForceCloseWithReason("done", "gt-a", "gt-b", "gt-c") }},
	}
	// from is the directory the wrapper starts in: the rig itself, or the town
	// above it, where the ids route to the rig's store.
	froms := []struct {
		name string
		from func(rigPath string) string
	}{
		{"rig wrapper", func(rigPath string) string { return rigPath }},
		{"town wrapper", func(rigPath string) string { return filepath.Dir(rigPath) }},
	}
	for _, c := range closes {
		for _, f := range froms {
			t.Run(c.method+"/"+f.name, func(t *testing.T) {
				t.Parallel()
				rigPath := trackerRouteTown(t, BackendTracker)
				var calls []string
				open := func(string, string) (TrackerStore, error) {
					return trackerCloseStore{calls: &calls, refuse: partial}, nil
				}
				r := newRecorder(func([]string) reply { return reply{stdout: bdCreateJSON} })
				b := newBeads(beadsFields{workDir: f.from(rigPath), isolated: true, exec: r.exec, trackerOpen: open})

				var pe *PartialCloseError
				if err := c.run(b); !errors.As(err, &pe) {
					t.Fatalf("%s() error = %T %v, want a *PartialCloseError", c.method, err, err)
				}
				if !slices.Equal(pe.Closed, partial.Closed) || !slices.Equal(pe.NotClosed, partial.NotClosed) {
					t.Fatalf("%s() closed %v and not closed %v, want %v and %v", c.method, pe.Closed, pe.NotClosed, partial.Closed, partial.NotClosed)
				}
				if bdCalls := r.argvs(); len(bdCalls) > 0 {
					t.Fatalf("%s() ran bd %d time(s), want none:\n%s", c.method, len(bdCalls), strings.Join(bdCalls, "\n"))
				}
			})
		}
	}
}

// trackerNoteStore records each comment, link, note and gate check in calls and
// returns refuse. texts, when set, keeps each comment's text.
type trackerNoteStore struct {
	TrackerStore
	calls  *[]string
	refuse error
	texts  *[]string
}

// note records name as a store call and returns refuse.
func (s trackerNoteStore) note(name string) error {
	*s.calls = append(*s.calls, name)
	return s.refuse
}

func (s trackerNoteStore) AddComment(_, text string) error {
	if s.texts != nil {
		*s.texts = append(*s.texts, text)
	}
	return s.note("AddComment")
}

func (s trackerNoteStore) AddCommentAs(_, author, text string) error {
	if s.texts != nil {
		*s.texts = append(*s.texts, text)
	}
	return s.note("AddCommentAs " + author)
}

func (s trackerNoteStore) AddDependency(string, string) error { return s.note("AddDependency") }

func (s trackerNoteStore) AddTypedDependency(string, string, string) error {
	return s.note("AddTypedDependency")
}

func (s trackerNoteStore) RemoveDependency(string, string) error { return s.note("RemoveDependency") }

func (s trackerNoteStore) AppendNotes(string, string) error { return s.note("AppendNotes") }

func (s trackerNoteStore) GateCheck(...string) (string, error) { return "", s.note("GateCheck") }

// TestTrackerStoreNotesAndLinksGoToStore: on a tracker rig each comment, link,
// note and gate check reaches the store and runs no bd; a Dolt rig runs bd. Each
// call that names an id also reaches the store from a plain wrapper in the town;
// a gate check names none and does not. An opener or store error is returned,
// with no bd run.
func TestTrackerStoreNotesAndLinksGoToStore(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		backend   string // the rig's route backend; "" is Dolt
		openErr   error  // what the opener refuses with, instead of a store
		refuse    error  // what the store's writes return
		wantStore bool   // the call reaches the store
		fromTown  bool   // the call runs through a plain wrapper in the town
		wantBD    bool
		wantErr   error
	}{
		{name: "tracker rig writes to the store", backend: BackendTracker, wantStore: true},
		{name: "town route hands the id to the store", backend: BackendTracker, fromTown: true, wantStore: true},
		{name: "Dolt rig runs bd", wantBD: true},
		{name: "opener error is returned", backend: BackendTracker, openErr: errTrackerOpen, wantErr: errTrackerOpen},
		{name: "store error is returned", backend: BackendTracker, refuse: errTrackerWrite, wantStore: true, wantErr: errTrackerWrite},
	}
	writes := []struct {
		method        string
		store         string
		fromTownStore string // the store call a fromTown case expects; empty means store
		run           func(*Beads) error
	}{
		{"AddComment", "AddComment", "", func(b *Beads) error { return b.AddComment("gt-abc", "note") }},
		{"AddCommentAs", "AddCommentAs gastown/witness", "AddComment", func(b *Beads) error { return b.AddCommentAs("gt-abc", "gastown/witness", "note") }},
		{"AddDependency", "AddDependency", "", func(b *Beads) error { return b.AddDependency("gt-abc", "gt-def") }},
		{"AddTypedDependency", "AddTypedDependency", "", func(b *Beads) error { return b.AddTypedDependency("gt-abc", "gt-def", "blocks") }},
		{"RemoveDependency", "RemoveDependency", "", func(b *Beads) error { return b.RemoveDependency("gt-abc", "gt-def") }},
		{"AppendNotes", "AppendNotes", "", func(b *Beads) error { return b.AppendNotes("gt-abc", "note") }},
		{"GateCheck", "GateCheck", "", func(b *Beads) error { _, err := b.GateCheck("human"); return err }},
	}
	for _, w := range writes {
		for _, tc := range cases {
			// GateCheck names no id, so a town wrapper decides it by the town directory.
			if tc.fromTown && w.method == "GateCheck" {
				continue
			}
			t.Run(tc.name+"/"+w.method, func(t *testing.T) {
				t.Parallel()
				rigPath := trackerRouteTown(t, tc.backend)
				var calls []string
				open := func(string, string) (TrackerStore, error) {
					if tc.openErr != nil {
						return nil, tc.openErr
					}
					return trackerNoteStore{calls: &calls, refuse: tc.refuse}, nil
				}
				r := newRecorder(func([]string) reply { return reply{stdout: bdCreateJSON} })
				b := trackerCaller(rigPath, tc.fromTown, open, r)

				if err := w.run(b); !errors.Is(err, tc.wantErr) {
					t.Fatalf("%s() error = %v, want %v", w.method, err, tc.wantErr)
				}
				var wantCalls []string
				if tc.wantStore {
					wantStore := w.store
					if tc.fromTown && w.fromTownStore != "" {
						wantStore = w.fromTownStore
					}
					wantCalls = []string{wantStore}
				}
				if !slices.Equal(calls, wantCalls) {
					t.Fatalf("%s() reached the store %v, want %v", w.method, calls, wantCalls)
				}
				bdCalls := r.argvs()
				if (len(bdCalls) > 0) != tc.wantBD {
					t.Fatalf("%s() ran bd %d time(s), want bd %t:\n%s", w.method, len(bdCalls), tc.wantBD, strings.Join(bdCalls, "\n"))
				}
				if w.method == "AddCommentAs" && tc.wantBD && !slices.ContainsFunc(bdCalls, func(c string) bool {
					return strings.Contains(c, "comments add gt-abc --author gastown/witness")
				}) {
					t.Fatalf("AddCommentAs() ran bd %q, want comments add gt-abc --author gastown/witness", bdCalls)
				}
			})
		}
	}
}

// TestTrackerStoreCommentAuthor: a comment on the tracker store is recorded as
// the wrapper's actor, else BD_ACTOR from the environment its bd calls start
// from, else with no author named. The wrapper's actor wins over BD_ACTOR.
func TestTrackerStoreCommentAuthor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		actor   string   // the wrapper's actor (WithActor)
		baseEnv []string // the environment the wrapper's bd calls start from
		town    bool     // a plain wrapper in the town, which decides the call by its id
		want    string   // the call the store receives
	}{
		{name: "wrapper actor", actor: "gastown/witness", baseEnv: []string{"PATH=/usr/bin:/bin"}, want: "AddCommentAs gastown/witness"},
		{name: "wrapper actor over BD_ACTOR", actor: "gastown/witness", baseEnv: []string{"BD_ACTOR=gastown/patrol"}, want: "AddCommentAs gastown/witness"},
		{name: "BD_ACTOR from the environment", baseEnv: []string{"BD_ACTOR=gastown/patrol"}, want: "AddCommentAs gastown/patrol"},
		{name: "no author", baseEnv: []string{"PATH=/usr/bin:/bin"}, want: "AddComment"},
		{name: "no author from the town", town: true, baseEnv: []string{"PATH=/usr/bin:/bin"}, want: "AddComment"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rigPath := trackerRouteTown(t, BackendTracker)
			var calls []string
			open := func(string, string) (TrackerStore, error) { return trackerNoteStore{calls: &calls}, nil }
			r := newRecorder(func([]string) reply { return reply{stdout: bdCreateJSON} })
			b := newBeads(beadsFields{workDir: rigPath, actor: tc.actor, baseEnv: tc.baseEnv, exec: r.exec, trackerOpen: open})
			if tc.town {
				b = NewPlain(filepath.Dir(rigPath), tc.baseEnv, WithTrackerOpener(open))
				b.exec = r.exec
			}

			if err := b.AddComment("gt-abc", "note"); err != nil {
				t.Fatalf("AddComment() error = %v, want the store's answer", err)
			}
			if !slices.Equal(calls, []string{tc.want}) {
				t.Fatalf("AddComment() reached the store %v, want %v", calls, tc.want)
			}
			if bdCalls := r.argvs(); len(bdCalls) != 0 {
				t.Fatalf("AddComment() ran bd %d time(s), want none:\n%s", len(bdCalls), strings.Join(bdCalls, "\n"))
			}
		})
	}
}

var errTrackerForbidden = errors.New("tracker refused the admin-only write with HTTP 403")

// trackerAdminStore records each config and key-value call in calls; its writes return refuse.
type trackerAdminStore struct {
	TrackerStore
	calls  *[]string
	refuse error
}

func (s trackerAdminStore) note(name string) string {
	*s.calls = append(*s.calls, name)
	return "from the tracker"
}

func (s trackerAdminStore) write(name string) error {
	*s.calls = append(*s.calls, name)
	return s.refuse
}

func (s trackerAdminStore) ConfigGet(string) (string, error) { return s.note("ConfigGet"), nil }

func (s trackerAdminStore) ConfigSet(string, string) error { return s.write("ConfigSet") }

func (s trackerAdminStore) KVList() (map[string]string, error) {
	return map[string]string{"gt.note": s.note("KVList")}, nil
}

func (s trackerAdminStore) KVGet(string) (string, error) { return s.note("KVGet"), nil }

func (s trackerAdminStore) KVSet(string, string) error { return s.write("KVSet") }

func kvNote(kvs map[string]string, err error) (string, error) { return kvs["gt.note"], err }

// TestTrackerStoreConfigAndKVGoToStore: on a tracker rig the config and key-value
// calls reach the store and run no bd, and a write returns the store's refusal as it
// is. A Dolt rig runs bd; an opener error is returned with no bd and no store call.
func TestTrackerStoreConfigAndKVGoToStore(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		backend string // the rig's route backend; "" is Dolt
		openErr error  // what the opener refuses with, instead of a store
		refuse  error  // what the store's writes return
	}{
		{name: "tracker rig answers from the store", backend: BackendTracker},
		{name: "Dolt rig runs bd"},
		{name: "opener error is returned", backend: BackendTracker, openErr: errTrackerOpen},
		{name: "store refusal is returned as it is", backend: BackendTracker, refuse: errTrackerForbidden},
	}
	calls := map[string]struct {
		call  func(*Beads) (string, error)
		write bool
		want  string
	}{
		"ConfigGet": {func(b *Beads) (string, error) { return b.ConfigGet("beads.role") }, false, "from the tracker"},
		"ConfigSet": {func(b *Beads) (string, error) { return "", b.ConfigSet("beads.role", "tracker") }, true, ""},
		"KVList":    {func(b *Beads) (string, error) { return kvNote(b.KVList()) }, false, "from the tracker"},
		"KVGet":     {func(b *Beads) (string, error) { return b.KVGet("gt.note") }, false, "from the tracker"},
		"KVSet":     {func(b *Beads) (string, error) { return "", b.KVSet("gt.note", "from the caller") }, true, ""},
	}
	for name, c := range calls {
		for _, tc := range cases {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				rigPath := trackerRouteTown(t, tc.backend)
				var seen []string
				open := func(string, string) (TrackerStore, error) {
					if tc.openErr != nil {
						return nil, tc.openErr
					}
					return trackerAdminStore{calls: &seen, refuse: tc.refuse}, nil
				}
				r := newRecorder(func([]string) reply { return reply{stdout: "from bd"} })
				b := newBeads(beadsFields{workDir: rigPath, isolated: true, exec: r.exec, trackerOpen: open})

				got, err := c.call(b)
				onStore := tc.backend == BackendTracker && tc.openErr == nil
				wantErr := tc.openErr
				if c.write && tc.refuse != nil {
					wantErr = tc.refuse
				}
				if onStore || wantErr != nil {
					if !errors.Is(err, wantErr) || (onStore && got != c.want) {
						t.Fatalf("%s() = %q, %v; want %q and error %v", name, got, err, c.want, wantErr)
					}
				}
				var wantCalls []string
				if onStore {
					wantCalls = []string{name}
				}
				if !slices.Equal(seen, wantCalls) {
					t.Fatalf("%s() reached the store %v, want %v", name, seen, wantCalls)
				}
				if bdCalls := r.argvs(); (len(bdCalls) > 0) != (tc.backend != BackendTracker) {
					t.Fatalf("%s() ran bd %d time(s), want bd %t:\n%s", name, len(bdCalls), tc.backend != BackendTracker, strings.Join(bdCalls, "\n"))
				}
			})
		}
	}
}

// trackerCountStore answers both count reads and records each call; err is what both return.
type trackerCountStore struct {
	TrackerStore
	calls *[]string
	err   error
}

func (s trackerCountStore) CountIssues() (int, error) {
	*s.calls = append(*s.calls, "CountIssues")
	return 7, s.err
}

func (s trackerCountStore) StatsJSON() ([]byte, error) {
	*s.calls = append(*s.calls, "StatsJSON")
	return []byte("tracker"), s.err
}

// TestTrackerStoreCountsGoToStore: on a tracker rig the count reads reach the store and run no bd,
// and a store error comes back as it is. A Dolt rig runs bd; an opener error is returned.
func TestTrackerStoreCountsGoToStore(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name              string
		backend           string
		openErr, storeErr error
	}{
		{name: "tracker rig answers from the store", backend: BackendTracker},
		{name: "Dolt rig runs bd"},
		{name: "opener error is returned", backend: BackendTracker, openErr: errTrackerOpen},
		{name: "store error is returned as it is", backend: BackendTracker, storeErr: errTrackerForbidden},
	}
	reads := map[string]struct {
		read func(*Beads) (string, error)
		want string
	}{
		"CountIssues": {func(b *Beads) (string, error) { n, err := b.CountIssues(); return fmt.Sprint(n), err }, "7"},
		"StatsJSON":   {func(b *Beads) (string, error) { out, err := b.StatsJSON(); return string(out), err }, "tracker"},
	}
	for name, c := range reads {
		for _, tc := range cases {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				var seen []string
				open := func(string, string) (TrackerStore, error) {
					if tc.openErr != nil {
						return nil, tc.openErr
					}
					return trackerCountStore{calls: &seen, err: tc.storeErr}, nil
				}
				r := newRecorder(func([]string) reply { return reply{stdout: "count\n99\n"} })
				b := newBeads(beadsFields{workDir: trackerRouteTown(t, tc.backend), isolated: true, exec: r.exec, trackerOpen: open})

				got, err := c.read(b)
				onStore := tc.backend == BackendTracker && tc.openErr == nil
				wantErr := cmp.Or(tc.openErr, tc.storeErr)
				if !errors.Is(err, wantErr) || (onStore && wantErr == nil && got != c.want) {
					t.Fatalf("%s() = %q, %v; want %q and error %v", name, got, err, c.want, wantErr)
				}
				var wantCalls []string
				if onStore {
					wantCalls = []string{name}
				}
				if !slices.Equal(seen, wantCalls) {
					t.Fatalf("%s() reached the store %v, want %v", name, seen, wantCalls)
				}
				if bdCalls := r.argvs(); (len(bdCalls) > 0) != (tc.backend != BackendTracker) {
					t.Fatalf("%s() ran bd %d time(s), want bd %t:\n%s", name, len(bdCalls), tc.backend != BackendTracker, strings.Join(bdCalls, "\n"))
				}
			})
		}
	}
}

// trackerWispStore answers the wisp and event reads, recording each call; err is returned by each.
type trackerWispStore struct {
	TrackerStore
	calls *[]string
	err   error
}

func (s trackerWispStore) MolWispList() ([]*Issue, error) {
	*s.calls = append(*s.calls, "MolWispList")
	return []*Issue{trackerIssue()}, s.err
}

func (s trackerWispStore) WispGCCandidates(time.Duration) ([]string, error) {
	*s.calls = append(*s.calls, "WispGCCandidates")
	return []string{"gt-abc"}, s.err
}

func (s trackerWispStore) EventsTail(int64, int) (*EventsPage, error) {
	*s.calls = append(*s.calls, "EventsTail")
	return &EventsPage{Records: []EventRecord{{Seq: 7, Op: "close", IssueID: "gt-abc"}}, NextSince: 7}, s.err
}

// TestTrackerStoreWispAndEventReadsGoToStore: on a tracker rig the wisp, gc and event
// reads reach the store and run no bd; a store error comes back as it is. A Dolt rig runs bd.
func TestTrackerStoreWispAndEventReadsGoToStore(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name              string
		backend           string
		openErr, storeErr error
	}{
		{name: "tracker rig answers from the store", backend: BackendTracker},
		{name: "Dolt rig runs bd"},
		{name: "opener error is returned", backend: BackendTracker, openErr: errTrackerOpen},
		{name: "store error is returned as it is", backend: BackendTracker, storeErr: errTrackerForbidden},
	}
	reads := map[string]struct {
		read func(*Beads) (string, error)
		want string
	}{
		"MolWispList": {func(b *Beads) (string, error) { issues, err := b.MolWispList(); return fmt.Sprint(len(issues)), err }, "1"},
		"WispGCCandidates": {func(b *Beads) (string, error) {
			ids, err := b.WispGCCandidates(time.Hour)
			return strings.Join(ids, ","), err
		}, "gt-abc"},
		"EventsTail": {func(b *Beads) (string, error) {
			page, err := b.EventsTail(0, 0)
			if err != nil {
				return "", err
			}
			return fmt.Sprint(page.NextSince), nil
		}, "7"},
	}
	for name, c := range reads {
		for _, tc := range cases {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				var seen []string
				open := func(string, string) (TrackerStore, error) {
					if tc.openErr != nil {
						return nil, tc.openErr
					}
					return trackerWispStore{calls: &seen, err: tc.storeErr}, nil
				}
				r := newRecorder(func(args []string) reply {
					if slices.Contains(args, "events") {
						return reply{stdout: tailEnvelope}
					}
					return reply{stdout: "{}"}
				})
				b := newBeads(beadsFields{workDir: trackerRouteTown(t, tc.backend), isolated: true, exec: r.exec, trackerOpen: open})

				got, err := c.read(b)
				onStore := tc.backend == BackendTracker && tc.openErr == nil
				wantErr := cmp.Or(tc.openErr, tc.storeErr)
				if !errors.Is(err, wantErr) || (onStore && wantErr == nil && got != c.want) {
					t.Fatalf("%s() = %q, %v; want %q and error %v", name, got, err, c.want, wantErr)
				}
				var wantCalls []string
				if onStore {
					wantCalls = []string{name}
				}
				if !slices.Equal(seen, wantCalls) {
					t.Fatalf("%s() reached the store %v, want %v", name, seen, wantCalls)
				}
				if bdCalls := r.argvs(); (len(bdCalls) > 0) != (tc.backend != BackendTracker) {
					t.Fatalf("%s() ran bd %d time(s), want bd %t:\n%s", name, len(bdCalls), tc.backend != BackendTracker, strings.Join(bdCalls, "\n"))
				}
			})
		}
	}
}

// TestTrackerStoreEventsTruncationReachesCaller: a pruned-past since the store refuses
// reaches the caller as the store's own error, with no bd run.
func TestTrackerStoreEventsTruncationReachesCaller(t *testing.T) {
	t.Parallel()
	want := &EventsTruncatedError{Since: 3, Floor: 40, Head: 90}
	open := func(string, string) (TrackerStore, error) {
		return trackerWispStore{calls: new([]string), err: want}, nil
	}
	r := newRecorder(nil)
	b := newBeads(beadsFields{workDir: trackerRouteTown(t, BackendTracker), isolated: true, exec: r.exec, trackerOpen: open})
	_, err := b.EventsTail(3, 0)
	var trunc *EventsTruncatedError
	if !errors.As(err, &trunc) || trunc != want {
		t.Fatalf("EventsTail(3) error = %v, want the store's truncation %v as it is", err, want)
	}
	if bdCalls := r.argvs(); len(bdCalls) != 0 {
		t.Fatalf("EventsTail(3) ran bd %d time(s):\n%s", len(bdCalls), strings.Join(bdCalls, "\n"))
	}
}

// TestTrackerStorePlainWrapperDecidesByEnvBeadsDir: a plain wrapper in the town
// whose env names a rig's BEADS_DIR is decided by that rig, since bd runs with
// that environment. The tracker rig answers from the store and runs no bd; the
// Dolt rig runs bd.
func TestTrackerStorePlainWrapperDecidesByEnvBeadsDir(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		backend string // the rig's route backend; "" is Dolt
		wantBD  bool
		want    string
	}{
		{name: "tracker rig answers from the store", backend: BackendTracker, want: "from the tracker"},
		{name: "Dolt rig runs bd", wantBD: true, want: "from bd"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rigPath := trackerRouteTown(t, tc.backend)
			env := []string{"BEADS_DIR=" + filepath.Join(rigPath, ".beads")}
			r := newRecorder(func([]string) reply { return reply{stdout: bdTrackerJSON} })
			open := func(string, string) (TrackerStore, error) { return fakeTrackerStore{}, nil }
			b := NewPlain(filepath.Dir(rigPath), env, WithTrackerOpener(open))
			b.exec = r.exec

			issue, err := b.Show("gt-abc")
			if err != nil {
				t.Fatalf("Show() error = %v", err)
			}
			if issue.Title != tc.want {
				t.Fatalf("Show() title = %q, want %q", issue.Title, tc.want)
			}
			if calls := r.argvs(); (len(calls) > 0) != tc.wantBD {
				t.Fatalf("Show() ran bd %d time(s), want bd %t:\n%s", len(calls), tc.wantBD, strings.Join(calls, "\n"))
			}
		})
	}
}

// TestTrackerStoreOpenTrackerStore: OpenTrackerStore calls the process default
// opener once with its two arguments and returns the opener's store and error
// unchanged. With none registered it returns the no-opener error. It sets the
// default, so it is not parallel, and restores it after.
func TestTrackerStoreOpenTrackerStore(t *testing.T) {
	prev := trackerOpenerDefault
	t.Cleanup(func() { RegisterTrackerOpener(prev) })
	cases := []struct {
		name       string
		registered bool
		store      TrackerStore // the registered opener's store, returned as it is
		err        error        // the registered opener's error, returned as it is
		wantMsg    string       // the no-opener error's text, when none is registered
	}{
		{name: "no opener registered", wantMsg: "no tracker opener is registered"},
		{name: "registered opener's store is returned", registered: true, store: fakeTrackerStore{}},
		{name: "registered opener's error is returned as it is", registered: true, err: errTrackerOpen},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls [][2]string
			RegisterTrackerOpener(nil)
			if tc.registered {
				RegisterTrackerOpener(func(town, dir string) (TrackerStore, error) {
					calls = append(calls, [2]string{town, dir})
					return tc.store, tc.err
				})
			}

			store, err := OpenTrackerStore("/town", "/town/gastown/.beads")
			switch {
			case tc.wantMsg != "" && (err == nil || err.Error() != tc.wantMsg):
				t.Fatalf("OpenTrackerStore() error = %v, want %q", err, tc.wantMsg)
			case tc.wantMsg == "" && err != tc.err:
				t.Fatalf("OpenTrackerStore() error = %v, want %v", err, tc.err)
			case store != tc.store:
				t.Fatalf("OpenTrackerStore() store = %v, want %v", store, tc.store)
			}
			var wantCalls [][2]string
			if tc.registered {
				wantCalls = [][2]string{{"/town", "/town/gastown/.beads"}}
			}
			if !slices.Equal(calls, wantCalls) {
				t.Fatalf("opener calls = %v, want %v", calls, wantCalls)
			}
		})
	}
}

// TestTrackerStoreOpenerSurvivesPlainCopies: WithTimeout and WithProcessGroup
// copy a plain wrapper's opener, so a copy on a tracker rig answers from the
// store and runs no bd.
func TestTrackerStoreOpenerSurvivesPlainCopies(t *testing.T) {
	t.Parallel()
	copies := map[string]func(*Beads) *Beads{
		"WithTimeout":      func(b *Beads) *Beads { return b.WithTimeout(time.Hour) },
		"WithProcessGroup": func(b *Beads) *Beads { return b.WithProcessGroup() },
	}
	for name, copyOf := range copies {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rigPath := trackerRouteTown(t, BackendTracker)
			r := newRecorder(func([]string) reply { return reply{stdout: bdTrackerJSON} })
			open := func(string, string) (TrackerStore, error) { return fakeTrackerStore{}, nil }
			b := NewPlain(rigPath, nil, WithTrackerOpener(open))
			b.exec = r.exec

			issue, err := copyOf(b).Show("gt-abc")
			if err != nil {
				t.Fatalf("%s copy Show() error = %v", name, err)
			}
			if issue.Title != "from the tracker" {
				t.Fatalf("%s copy Show() title = %q, want the store's %q", name, issue.Title, "from the tracker")
			}
			if calls := r.argvs(); len(calls) != 0 {
				t.Fatalf("%s copy Show() ran bd %d time(s), want none:\n%s", name, len(calls), strings.Join(calls, "\n"))
			}
		})
	}
}

// trackerMRStore is a tracker store with wisps: an Ephemeral List answers the
// wisps carrying the label and records its options; err, when set, fails it.
type trackerMRStore struct {
	TrackerStore
	wisps []*Issue
	calls *[]ListOptions
	err   error
}

func (s trackerMRStore) List(opts ListOptions) ([]*Issue, error) {
	if !opts.Ephemeral {
		return nil, nil
	}
	*s.calls = append(*s.calls, opts)
	if s.err != nil {
		return nil, s.err
	}
	var out []*Issue
	for _, w := range s.wisps {
		if HasLabel(w, opts.Label) {
			cp := *w
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (s trackerMRStore) ShowMultiple(ids []string) (map[string]*Issue, error) {
	out := make(map[string]*Issue, len(ids))
	for _, w := range s.wisps {
		if slices.Contains(ids, w.ID) {
			cp := *w
			out[w.ID] = &cp
		}
	}
	return out, nil
}

// trackerMRWisps are the open and closed merge-request wisps the tracker holds.
func trackerMRWisps() []*Issue {
	return []*Issue{
		{ID: "gt-wisp-mr-open", Status: "open", Labels: []string{"gt:merge-request"}},
		{ID: "gt-wisp-mr-closed", Status: "closed", Labels: []string{"gt:merge-request"}},
	}
}

// TestTrackerStoreMergeRequestWispsGoToStore: on a tracker rig the merge-request
// list reads its wisps from the store and runs no bd; a store or opener error is
// returned, and a Dolt rig runs bd sql.
func TestTrackerStoreMergeRequestWispsGoToStore(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name              string
		backend           string
		openErr, storeErr error
		opensBeforeErr    int
		wantIDs           []string
		wantStoreReads    int
		wantErr           error
		wantBD            bool
	}{
		{name: "tracker rig answers from the store", backend: BackendTracker, wantIDs: []string{"gt-wisp-mr-open", "gt-wisp-mr-closed"}, wantStoreReads: 1},
		{name: "opener error on the issues read is returned", backend: BackendTracker, openErr: errTrackerOpen, wantErr: errTrackerOpen},
		{name: "opener error on the wisp read is returned", backend: BackendTracker, openErr: errTrackerOpen, opensBeforeErr: 1, wantErr: errTrackerOpen},
		{name: "store error is returned as it is", backend: BackendTracker, storeErr: errTrackerForbidden, wantStoreReads: 1, wantErr: errTrackerForbidden},
		{name: "Dolt rig reads bd sql", wantIDs: []string{"gt-sql-mr-open", "gt-sql-mr-closed"}, wantBD: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls []ListOptions
			// The issues read opens the store first; the wisp read opens it again.
			// opensBeforeErr opens succeed, then openErr is returned.
			opens := 0
			open := func(string, string) (TrackerStore, error) {
				opens++
				if tc.openErr != nil && opens > tc.opensBeforeErr {
					return nil, tc.openErr
				}
				return trackerMRStore{wisps: trackerMRWisps(), calls: &calls, err: tc.storeErr}, nil
			}
			replies := map[string]string{"sql": mergeRequestSQLRows, "show": mergeRequestSQLShow}
			r := newRecorder(func(args []string) reply { return reply{stdout: cmp.Or(replies[args[0]], "[]")} })
			b := newBeads(beadsFields{workDir: trackerRouteTown(t, tc.backend), isolated: true, exec: r.exec, trackerOpen: open})

			mrs, err := b.ListMergeRequests(ListOptions{Label: "gt:merge-request", Status: "all", Priority: -1})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("ListMergeRequests() error = %v, want %v", err, tc.wantErr)
			}
			var ids []string
			for _, mr := range mrs {
				ids = append(ids, mr.ID)
			}
			if !slices.Equal(ids, tc.wantIDs) {
				t.Fatalf("ListMergeRequests() ids = %v, want %v", ids, tc.wantIDs)
			}
			if len(calls) != tc.wantStoreReads {
				t.Fatalf("store wisp reads = %d, want %d", len(calls), tc.wantStoreReads)
			}
			if bdCalls := r.argvs(); (len(bdCalls) > 0) != tc.wantBD {
				t.Fatalf("ListMergeRequests() ran bd %d time(s), want bd %t:\n%s", len(bdCalls), tc.wantBD, strings.Join(bdCalls, "\n"))
			}
		})
	}
}

// TestTrackerStoreWispListSendsListOptions: each label is listed through the store
// as an Ephemeral read of every status, with infra and no limit.
func TestTrackerStoreWispListSendsListOptions(t *testing.T) {
	t.Parallel()
	var calls []ListOptions
	open := func(string, string) (TrackerStore, error) {
		return trackerMRStore{wisps: trackerMRWisps(), calls: &calls}, nil
	}
	b := newBeads(beadsFields{workDir: trackerRouteTown(t, BackendTracker), isolated: true, exec: newRecorder(nil).exec, trackerOpen: open})

	if _, err := b.listWispsByLabels([]string{"gt:merge-request", "gt:agent"}); err != nil {
		t.Fatalf("listWispsByLabels() error = %v", err)
	}
	var got []string
	for _, opts := range calls {
		got = append(got, fmt.Sprintf("%s/%s/ephemeral=%t/infra=%t/limit=%d", opts.Label, opts.Status, opts.Ephemeral, opts.IncludeInfra, opts.Limit))
	}
	want := []string{"gt:merge-request/all/ephemeral=true/infra=true/limit=0", "gt:agent/all/ephemeral=true/infra=true/limit=0"}
	if !slices.Equal(got, want) {
		t.Fatalf("store wisp reads = %v, want %v", got, want)
	}
}

// TestTrackerStoreWispListReturnsEachWispOnce: a wisp carrying two of the labels
// comes back once, Ephemeral.
func TestTrackerStoreWispListReturnsEachWispOnce(t *testing.T) {
	t.Parallel()
	wisps := []*Issue{{ID: "gt-wisp-both", Labels: []string{"gt:merge-request", "gt:wip"}}, {ID: "gt-wisp-wip", Labels: []string{"gt:wip"}}}
	var calls []ListOptions
	open := func(string, string) (TrackerStore, error) { return trackerMRStore{wisps: wisps, calls: &calls}, nil }
	b := newBeads(beadsFields{workDir: trackerRouteTown(t, BackendTracker), isolated: true, exec: newRecorder(nil).exec, trackerOpen: open})

	got, err := b.listWispsByLabels([]string{"gt:merge-request", "gt:wip"})
	if err != nil {
		t.Fatalf("listWispsByLabels() error = %v", err)
	}
	var ids []string
	for _, w := range got {
		ids = append(ids, w.ID)
		if !w.Ephemeral {
			t.Errorf("listWispsByLabels() wisp %s Ephemeral = false, want true", w.ID)
		}
	}
	if want := []string{"gt-wisp-both", "gt-wisp-wip"}; !slices.Equal(ids, want) {
		t.Fatalf("listWispsByLabels() ids = %v, want %v: each wisp once", ids, want)
	}
}

// errBDRefused is the failure a bd fake gives each call: a Dolt id's call must return it.
var errBDRefused = errors.New("bd refused the id call")

// trackerRouteStore is the tracker store a dependency read or release is routed to;
// it records each such call in calls.
type trackerRouteStore struct {
	fakeTrackerStore
	calls *[]string
}

func (s trackerRouteStore) DepListUp(string, string) ([]IssueDep, error) {
	*s.calls = append(*s.calls, "DepListUp")
	return trackerDeps(), nil
}

func (s trackerRouteStore) Release(string) error {
	*s.calls = append(*s.calls, "Release")
	return nil
}

// TestTrackerStoreOrdinaryTownWrapperRoutesByID: an ordinary wrapper in the town (not
// pinned, rig-local or plain) sends a dependency read or a release of a tracker id to
// the store and runs no bd, as a plain wrapper does. A NewPinned wrapper on the town's
// beads directory keeps that directory, so the same calls run bd and never reach the store.
func TestTrackerStoreOrdinaryTownWrapperRoutesByID(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		pinned    bool // NewPinned on the town's beads directory, not New on the town root
		wantStore bool
	}{
		{name: "ordinary town wrapper reaches the store", wantStore: true},
		{name: "pinned town wrapper keeps its directory", pinned: true},
	}
	calls := []struct {
		method string
		run    func(*Beads) error
	}{
		{"DepListUp", func(b *Beads) error {
			_, err := b.DepListUp("gt-abc", "")
			return err
		}},
		{"Release", func(b *Beads) error { return b.Release("gt-abc") }},
	}
	for _, c := range calls {
		for _, tc := range cases {
			t.Run(tc.name+"/"+c.method, func(t *testing.T) {
				t.Parallel()
				townRoot := filepath.Dir(trackerRouteTown(t, BackendTracker))
				var reached []string
				open := func(string, string) (TrackerStore, error) {
					return trackerRouteStore{calls: &reached}, nil
				}
				r := newRecorder(trackerReadBD)
				var b *Beads
				if tc.pinned {
					b = NewPinned(filepath.Join(townRoot, ".beads"), WithTrackerOpener(open))
				} else {
					b = New(townRoot, WithTrackerOpener(open))
				}
				b.exec = r.exec

				if err := c.run(b); err != nil {
					t.Fatalf("%s() error = %v, want nil", c.method, err)
				}
				var wantStore []string
				if tc.wantStore {
					wantStore = []string{c.method}
				}
				if !slices.Equal(reached, wantStore) {
					t.Fatalf("%s() reached the store %q, want %q", c.method, reached, wantStore)
				}
				if bdCalls := r.argvs(); (len(bdCalls) > 0) == tc.wantStore {
					t.Fatalf("%s() ran bd %d time(s), want bd %t:\n%s", c.method, len(bdCalls), !tc.wantStore, strings.Join(bdCalls, "\n"))
				}
			})
		}
	}
}

// TestTrackerStoreOrdinaryWrapperRefusesMixedIDs: an ordinary wrapper's dependency
// write whose two ids name a tracker rig and another rig is refused, and runs
// neither the store nor bd.
func TestTrackerStoreOrdinaryWrapperRefusesMixedIDs(t *testing.T) {
	t.Parallel()
	townRoot := filepath.Dir(trackerRouteTown(t, BackendTracker))
	writeRouteTable(t, townRoot,
		fmt.Sprintf(`{"prefix":"gt-","path":"gastown/mayor/rig","backend":%q}`, BackendTracker)+"\n"+
			`{"prefix":"ot-","path":"otherrig/mayor/rig"}`+"\n")
	var reached []string
	open := func(string, string) (TrackerStore, error) {
		return trackerRouteStore{calls: &reached}, nil
	}
	r := newRecorder(func([]string) reply { return reply{err: errBDRefused} })
	b := New(townRoot, WithTrackerOpener(open))
	b.exec = r.exec

	err := b.AddDependency("gt-abc", "ot-abc")
	if err == nil || errors.Is(err, errBDRefused) {
		t.Fatalf("AddDependency(gt-abc, ot-abc) error = %v, want a routing refusal", err)
	}
	if len(reached) != 0 {
		t.Fatalf("AddDependency(gt-abc, ot-abc) reached the store %q, want none", reached)
	}
	if bdCalls := r.argvs(); len(bdCalls) != 0 {
		t.Fatalf("AddDependency(gt-abc, ot-abc) ran bd %d time(s), want none:\n%s", len(bdCalls), strings.Join(bdCalls, "\n"))
	}
}

// idRouteBeads is a plain wrapper, with no BEADS_DIR in its env, in a town of the
// rig gastown (gt-), on backend, and the Dolt rig otherrig (ot-). Its store is
// open, and its bd calls go to r.
func idRouteBeads(t *testing.T, backend string, open TrackerOpener, r *recorder) *Beads {
	t.Helper()
	townRoot := filepath.Dir(trackerRouteTown(t, BackendTracker))
	writeRouteTable(t, townRoot,
		fmt.Sprintf(`{"prefix":"gt-","path":"gastown/mayor/rig","backend":%q}`, backend)+"\n"+
			`{"prefix":"ot-","path":"otherrig/mayor/rig"}`+"\n")
	b := NewPlain(townRoot, nil, WithTrackerOpener(open))
	b.exec = r.exec
	return b
}

// TestTrackerStorePlainIDRoutingMixedIDs: a plain wrapper decides a call that names
// several ids by all of them. Ids in the one tracker rig reach the store; ids in
// Dolt rigs run bd and return its error; a tracker id beside an id of another rig
// is refused, and runs neither bd nor the store.
func TestTrackerStorePlainIDRoutingMixedIDs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		ids       []string
		wantStore bool  // the call reaches the store
		wantBD    bool  // the call runs bd
		wantErr   error // the error the call returns, unless it is refused
		refused   bool  // the call is refused before the store or bd
		badRoute  bool  // the tracker rig's route names a backend no rig has
	}{
		{name: "ids in the one tracker rig reach the store", ids: []string{"gt-abc", "gt-def"}, wantStore: true, wantErr: errTrackerWrite},
		{name: "a Dolt id runs bd and returns its error", ids: []string{"ot-abc"}, wantBD: true, wantErr: errBDRefused},
		{name: "ids in Dolt rigs run bd and return its error", ids: []string{"ot-abc", "ot-def"}, wantBD: true, wantErr: errBDRefused},
		{name: "tracker id before a Dolt id is refused", ids: []string{"gt-abc", "ot-abc"}, refused: true},
		{name: "Dolt id before a tracker id is refused", ids: []string{"ot-abc", "gt-abc"}, refused: true},
		{name: "a route naming an unknown backend refuses the id call", ids: []string{"gt-abc"}, refused: true, badRoute: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stored []string
			open := func(string, string) (TrackerStore, error) {
				return trackerWriteStore{calls: &stored, refuse: errTrackerWrite}, nil
			}
			backend := BackendTracker
			if tc.badRoute {
				backend = "sqlite"
			}
			r := newRecorder(func([]string) reply { return reply{err: errBDRefused} })
			b := idRouteBeads(t, backend, open, r)

			err := b.DeleteIssues(tc.ids...)
			switch {
			case tc.refused:
				if err == nil || errors.Is(err, errTrackerWrite) || errors.Is(err, errBDRefused) {
					t.Fatalf("DeleteIssues(%q) error = %v, want a routing refusal", tc.ids, err)
				}
			case !errors.Is(err, tc.wantErr):
				t.Fatalf("DeleteIssues(%q) error = %v, want %v", tc.ids, err, tc.wantErr)
			}
			var wantStored []string
			if tc.wantStore {
				wantStored = []string{"DeleteIssues"}
			}
			if !slices.Equal(stored, wantStored) {
				t.Fatalf("DeleteIssues(%q) store calls = %q, want %q", tc.ids, stored, wantStored)
			}
			if bdCalls := r.argvs(); (len(bdCalls) > 0) != tc.wantBD {
				t.Fatalf("DeleteIssues(%q) ran bd %d time(s), want bd %t:\n%s", tc.ids, len(bdCalls), tc.wantBD, strings.Join(bdCalls, "\n"))
			}
		})
	}
}

// rigRootRouteTown writes a town whose route table puts agentlab/mayor/rig on
// backend, with the store at the rig root's .beads (with a database file) and,
// when redirect is set, a redirect from the route's own .beads to it.
func rigRootRouteTown(t *testing.T, backend string, redirect bool) string {
	t.Helper()
	townRoot := t.TempDir()
	for _, dir := range []string{"mayor", ".beads", "agentlab/.beads", "agentlab/mayor/rig/.beads", "otherrig/.beads"} {
		if err := os.MkdirAll(filepath.Join(townRoot, dir), 0o755); err != nil {
			t.Fatalf("create %s: %v", dir, err)
		}
	}
	write := func(name, body string) {
		path := filepath.Join(townRoot, name)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	write("mayor/town.json", "{}\n")
	write(".beads/"+RoutesFileName, fmt.Sprintf(`{"prefix":"al-","path":"agentlab/mayor/rig","backend":%q}`+"\n", backend))
	write("agentlab/.beads/beads.db", "")
	if redirect {
		write("agentlab/mayor/rig/.beads/redirect", "../../.beads\n")
	}
	return townRoot
}

// TestOnTrackerRouteMatchesARigRootStore: onTrackerRoute finds the tracker
// route of a rig whose store is the rig root's .beads. Row (a) fails without
// the rig-root pass; rows (b)-(d) pin the Dolt refusal, another rig, and the
// town's own store; row (e) fails if the literal first pass is removed, since
// the route's own directory is not the rig root's .beads; row (f) follows the
// route's redirect to the rig root; row (g) pins the RigOnTracker error for a
// route with an unknown backend; row (h) refuses a store under the rig that is
// not its root's .beads.
func TestOnTrackerRouteMatchesARigRootStore(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		backend  string
		redirect bool
		dir      string // the wrapper's beads directory under the town
		want     bool
		wantErr  bool
	}{
		{"(a) rig-root store of a tracker rig", BackendTracker, true, "agentlab/.beads", true, false},
		{"(b) rig-root store of a dolt rig", BackendDolt, true, "agentlab/.beads", false, false},
		{"(c) another rig's directory", BackendTracker, true, "otherrig/.beads", false, false},
		{"(d) the town's own beads directory", BackendTracker, true, ".beads", false, false},
		{"(e) the route's own beads directory keeps the literal first pass", BackendTracker, false, "agentlab/mayor/rig/.beads", true, false},
		{"(f) the route's own beads directory through its redirect", BackendTracker, true, "agentlab/mayor/rig/.beads", true, false},
		{"(g) rig-root store of a route with an unknown backend", "sqlite", true, "agentlab/.beads", false, true},
		{"(h) a store under the rig but not its root", BackendTracker, true, "agentlab/elsewhere/.beads", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := rigRootRouteTown(t, tc.backend, tc.redirect)
			b := newBeads(beadsFields{workDir: townRoot, beadsDir: filepath.Join(townRoot, tc.dir), isolated: true})
			got, err := b.onTrackerRoute()
			if (err != nil) != tc.wantErr {
				t.Fatalf("onTrackerRoute() error = %v, want error %t", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("onTrackerRoute() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestPlainAddCommentAsOnATrackerRig: a plain wrapper with BEADS_DIR on the town
// routes AddCommentAs by bead id; a tracker rig writes through its store as the
// wrapper's actor, or as AddComment when it has none, a Dolt rig runs bd, and an
// unreadable route table errors.
func TestPlainAddCommentAsOnATrackerRig(t *testing.T) {
	t.Parallel()
	const own, seat, text = "daemon/patrol", "agentlab/polecats/beaker", "first line\nsecond line"
	cases := []struct {
		name                      string
		backend, author           string
		wantText, wantStore       string
		wantBD, badRoute, noActor bool
	}{
		{"tracker rig names a different author", BackendTracker, seat, text + "\n\n(written for " + seat + ")", "AddCommentAs " + own, false, false, false},
		{"tracker rig with its own author keeps the text", BackendTracker, own, text, "AddCommentAs " + own, false, false, false},
		{"tracker rig with no actor writes as AddComment", BackendTracker, seat, text + "\n\n(written for " + seat + ")", "AddComment", false, false, true},
		{"Dolt rig runs bd with --author", "", seat, text, "", true, false, false},
		{"unreadable route table is returned", BackendTracker, seat, "", "", false, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := filepath.Dir(trackerRouteTown(t, tc.backend))
			if tc.badRoute {
				path := filepath.Join(townRoot, ".beads", RoutesFileName)
				if err := errors.Join(os.Remove(path), os.Mkdir(path, 0o755)); err != nil {
					t.Fatalf("make route table unreadable: %v", err)
				}
			}
			var calls, texts []string
			open := func(string, string) (TrackerStore, error) { return trackerNoteStore{calls: &calls, texts: &texts}, nil }
			r := newRecorder(func([]string) reply { return reply{stdout: bdCreateJSON} })
			opts := []Option{WithTrackerOpener(open)}
			if !tc.noActor {
				opts = append(opts, WithActor(own))
			}
			b := NewPlain(townRoot, []string{"PATH=/usr/bin:/bin", "BEADS_DIR=" + filepath.Join(townRoot, ".beads")}, opts...)
			b.exec = r.exec
			err := b.AddCommentAs("gt-abc", tc.author, text)
			if tc.badRoute {
				if !errors.Is(err, syscall.EISDIR) || len(r.argvs()) != 0 {
					t.Fatalf("AddCommentAs() error = %v, bd %q; want EISDIR and no bd", err, r.argvs())
				}
				return
			}
			wantCalls, wantTexts := []string{tc.wantStore}, []string{tc.wantText}
			wantBD := []string{"comments add gt-abc --author " + tc.author + " " + text}
			if tc.wantBD {
				wantCalls, wantTexts = nil, nil
			} else {
				wantBD = nil
			}
			if err != nil || !slices.Equal(r.argvs(), wantBD) || !slices.Equal(calls, wantCalls) || !slices.Equal(texts, wantTexts) {
				t.Fatalf("AddCommentAs() error=%v bd %q store %q texts %q, want bd %q store %q texts %q", err, r.argvs(), calls, texts, wantBD, wantCalls, wantTexts)
			}
		})
	}
}
