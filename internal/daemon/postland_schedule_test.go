package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/landworker"
)

// scheduleTestAPI answers the runs read page by page and every run's one job log.
type scheduleTestAPI struct {
	runs    []forgejo.ActionRun
	perPage int // page size emulated when > 0
	listErr error
	pageErr int // the page whose read fails; 0 fails every page
	listNil bool
	log     string
	logErr  error
	lists   int
	maxPage int
}

func (a *scheduleTestAPI) ListRuns(_ context.Context, _, _ string, f forgejo.RunFilter) (*forgejo.RunList, error) {
	a.lists++
	a.maxPage = max(a.maxPage, f.Page)
	if a.listErr != nil && (a.pageErr == 0 || a.pageErr == f.Page) {
		return nil, a.listErr
	}
	if a.listNil {
		return nil, nil
	}
	runs := a.runs
	if a.perPage > 0 {
		start := min((max(f.Page, 1)-1)*a.perPage, len(a.runs))
		runs = a.runs[start:min(start+a.perPage, len(a.runs))]
	}
	return &forgejo.RunList{TotalCount: len(a.runs), Runs: runs}, nil
}

func (a *scheduleTestAPI) ListRunJobs(_ context.Context, _, _ string, runID int64) ([]forgejo.ActionRunJob, error) {
	return []forgejo.ActionRunJob{{ID: runID, Name: "integration"}}, nil
}

func (a *scheduleTestAPI) JobLogs(context.Context, string, string, int64) (string, error) {
	return a.log, a.logErr
}

// CombinedStatus is the rig's status read, which the scheduled watcher never makes.
func (a *scheduleTestAPI) CombinedStatus(context.Context, string, string, string) (*forgejo.CombinedStatus, error) {
	return nil, errors.New("the scheduled run read makes no status call")
}

// scheduleRun is a run with the given id, status and trigger; "" is a push run.
func scheduleRun(id int64, status, trigger string) forgejo.ActionRun {
	return forgejo.ActionRun{ID: id, Status: status, Event: "push", TriggerEvent: trigger, CommitSHA: "c0ffee", HTMLURL: fmt.Sprintf("https://forgejo.test/gt/gastown/actions/runs/%d", id)}
}

// schedulePageRuns is pushes push runs with ids above 10, then a failed scheduled run id when nonzero.
func schedulePageRuns(pushes int, schedID int64) []forgejo.ActionRun {
	runs := make([]forgejo.ActionRun, 0, pushes+1)
	for id := int64(pushes + 10); id > 10; id-- {
		runs = append(runs, scheduleRun(id, forgejo.RunStatusSuccess, ""))
	}
	if schedID != 0 {
		runs = append(runs, scheduleRun(schedID, forgejo.RunStatusFailure, "schedule"))
	}
	return runs
}

// scheduleBeads is the beads fake with write failures left; a negative count fails forever.
type scheduleBeads struct {
	*beadsfake.Fake
	failCreate, failComment int
}

func (b *scheduleBeads) Create(o beads.CreateOptions) (*beads.Issue, error) {
	if b.failCreate == 0 {
		return b.Fake.Create(o)
	}
	b.failCreate = max(b.failCreate-1, -1)
	return nil, errors.New("create failed")
}

func (b *scheduleBeads) AddComment(id, text string) error {
	if b.failComment == 0 {
		return b.Fake.AddComment(id, text)
	}
	b.failComment = max(b.failComment-1, -1)
	return errors.New("comment failed")
}

// scheduleTestJudge is a rig's judge over a state file in t's temp directory, reading the clock *now.
func scheduleTestJudge(t *testing.T, bd landworker.RedMainBeads, now *time.Time) *postLandSchedule {
	return &postLandSchedule{rig: "gastown", owner: "gt", repo: "gastown", beads: bd, path: filepath.Join(t.TempDir(), "gastown+integration-schedule.json"),
		now: func() time.Time { return *now }, write: atomicfile.EnsureDirAndWriteJSON, logf: discardLogger.Printf}
}

const scheduleRedLog = `2026-12-31T01:00:00.000Z {"Time":"2026-12-31T01:00:00Z","Action":"fail","Package":"example.com/beads/pkg","Test":"TestBoom"}
`

// TestPostLandScheduleJudgesEachRunOnce runs each row's reads and checks the beads and record.
func TestPostLandScheduleJudgesEachRunOnce(t *testing.T) {
	t.Parallel()
	failed := scheduleRun(10, forgejo.RunStatusFailure, "schedule")
	for _, tc := range []struct {
		name                                string
		runs, nextRuns                      []forgejo.ActionRun // nextRuns replaces runs before the second read
		perPage, pageErr                    int
		listErr                             error
		listNil                             bool
		log                                 string
		logErr                              error
		pre                                 []string // open beads seeded before the reads, by key after the title prefix
		state                               string   // the state file before the first read, "" for none
		writeErr                            bool     // every write fails
		reads                               int      // each one interval after the last
		restart                             bool     // a second judge reads the same state file after the reads
		failCreate, failComment             int      // failures injected into the beads fake; negative is forever
		wantFiled, wantClosed, wantComments int
		wantDetail, wantNoDetail            []string // substrings the first filed bead's description holds, and lacks
		wantRunID                           int64    // recorded in the file, or held after a failed write
		wantReadError, wantFileError        bool
		wantMaxPage                         int  // the highest page the runs API was asked for, 0 skips
		wantLoadErr                         bool // the state file cannot be read after the reads
	}{
		{name: "successful run files nothing", runs: []forgejo.ActionRun{scheduleRun(10, forgejo.RunStatusSuccess, "schedule")}, reads: 1, wantRunID: 10},
		{name: "successful run closes the beads its log passed", runs: []forgejo.ActionRun{scheduleRun(10, forgejo.RunStatusSuccess, "schedule")}, log: "landed-test: PASS example.com/beads/pkg TestBoom\n", pre: []string{"example.com/beads/pkg TestBoom"}, reads: 1, wantClosed: 1, wantRunID: 10},
		{name: "failed run files one bead naming the run and the test", runs: []forgejo.ActionRun{failed}, log: scheduleRedLog, reads: 1, wantFiled: 1, wantDetail: []string{failed.HTMLURL, "example.com/beads/pkg TestBoom"}, wantRunID: 10},
		{name: "same run id again files and comments nothing", runs: []forgejo.ActionRun{failed}, log: scheduleRedLog, reads: 2, wantFiled: 1, wantRunID: 10},
		{name: "a second judge on the same state file judges the recorded run once", runs: []forgejo.ActionRun{failed}, log: scheduleRedLog, reads: 1, restart: true, wantFiled: 1, wantRunID: 10},
		{name: "waiting, running, blocked and push runs file nothing", log: scheduleRedLog, reads: 1, runs: []forgejo.ActionRun{scheduleRun(9, forgejo.RunStatusFailure, ""), scheduleRun(11, forgejo.RunStatusWaiting, "schedule"), scheduleRun(12, forgejo.RunStatusRunning, "schedule"), scheduleRun(13, forgejo.RunStatusBlocked, "schedule")}},
		{name: "canceled run files nothing", runs: []forgejo.ActionRun{scheduleRun(14, forgejo.RunStatusCancelled, "schedule")}, log: scheduleRedLog, reads: 1, wantRunID: 14},
		{name: "list error files nothing and records the error", runs: []forgejo.ActionRun{failed}, listErr: errors.New("forgejo returned 500"), reads: 1, wantReadError: true},
		{name: "nil run list is an error", listNil: true, reads: 1, wantReadError: true},
		{name: "unwritable state holds the run in memory", runs: []forgejo.ActionRun{failed}, log: scheduleRedLog, writeErr: true, reads: 2, wantFiled: 1, wantRunID: 10},
		{name: "log read error still files the finding", runs: []forgejo.ActionRun{failed}, logErr: errors.New("log gone"), reads: 1, wantFiled: 1, wantDetail: []string{"log could not be read", failed.HTMLURL}, wantRunID: 10},
		{name: "log read error on a successful run leaves it unjudged", runs: []forgejo.ActionRun{scheduleRun(10, forgejo.RunStatusSuccess, "schedule")}, logErr: errors.New("log gone"), reads: 1, wantReadError: true},
		{name: "a failing Create leaves the run unjudged with file_error", runs: []forgejo.ActionRun{failed}, log: scheduleRedLog, failCreate: -1, reads: 2, wantFileError: true},
		{name: "a Create failure recovers on the next poll", runs: []forgejo.ActionRun{failed}, log: scheduleRedLog, failCreate: 1, reads: 2, wantFiled: 1, wantRunID: 10},
		{name: "a failing AddComment leaves the run unjudged with file_error", runs: []forgejo.ActionRun{failed}, log: scheduleRedLog, pre: []string{"(no test named)"}, failComment: -1, reads: 2, wantFiled: 1, wantFileError: true},
		{name: "an AddComment failure recovers on the next poll", runs: []forgejo.ActionRun{failed}, log: scheduleRedLog, pre: []string{"(no test named)"}, failComment: 1, reads: 2, wantFiled: 1, wantComments: 1, wantRunID: 10},
		{name: "a newer finished run is judged in place of the unfiled one", runs: []forgejo.ActionRun{failed}, nextRuns: []forgejo.ActionRun{scheduleRun(11, forgejo.RunStatusFailure, "schedule"), failed}, log: scheduleRedLog, failCreate: 1, reads: 2, wantFiled: 1, wantRunID: 11, wantDetail: []string{"https://forgejo.test/gt/gastown/actions/runs/11"}},
		{name: "a package-level fail event names the package with no trailing space", runs: []forgejo.ActionRun{failed}, log: "2026-12-31T01:00:00.000Z {\"Time\":\"2026-12-31T01:00:00Z\",\"Action\":\"fail\",\"Package\":\"example.com/beads/pkg\"}\n", reads: 1, wantFiled: 1, wantDetail: []string{"\nexample.com/beads/pkg"}, wantNoDetail: []string{"pkg "}, wantRunID: 10},
		{name: "control characters in a test name become spaces", runs: []forgejo.ActionRun{failed}, log: "2026-12-31T01:00:00.000Z {\"Time\":\"2026-12-31T01:00:00Z\",\"Action\":\"fail\",\"Package\":\"evil.com/a\\ninjected\",\"Test\":\"TestX\"}\n", reads: 1, wantFiled: 1, wantDetail: []string{"evil.com/a injected TestX"}, wantRunID: 10},
		{name: "a scheduled run on page two is judged", runs: schedulePageRuns(50, 10), perPage: 50, log: scheduleRedLog, reads: 1, wantFiled: 1, wantRunID: 10, wantMaxPage: 2},
		{name: "no finished scheduled run stops after four pages", runs: schedulePageRuns(200, 0), perPage: 50, reads: 1, wantMaxPage: 4},
		{name: "a ListRuns error on page two sets read_error", runs: schedulePageRuns(50, 10), perPage: 50, listErr: errors.New("forgejo returned 500"), pageErr: 2, reads: 1, wantReadError: true, wantMaxPage: 2},
		{name: "unreadable state judges nothing", runs: []forgejo.ActionRun{failed}, log: scheduleRedLog, state: "{not json", reads: 1, wantLoadErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bd := &scheduleBeads{Fake: beadsfake.New()}
			for _, key := range tc.pre {
				if _, err := bd.Create(beads.CreateOptions{Title: "post-land integration red: gastown " + key, Labels: []string{landworker.LabelPostLandIntegrationRed}, Priority: 1}); err != nil {
					t.Fatalf("seeding %q: %v", key, err)
				}
			}
			bd.failCreate, bd.failComment = tc.failCreate, tc.failComment
			api := &scheduleTestAPI{runs: tc.runs, perPage: tc.perPage, listErr: tc.listErr, pageErr: tc.pageErr, listNil: tc.listNil, log: tc.log, logErr: tc.logErr}
			now := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)
			j := scheduleTestJudge(t, bd, &now)
			if tc.writeErr {
				j.write = func(string, any) error { return errors.New("state directory is read-only") }
			}
			if tc.state != "" {
				if err := os.WriteFile(j.path, []byte(tc.state), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for read := 0; read < tc.reads; read++ {
				if read == 1 && tc.nextRuns != nil {
					api.runs = tc.nextRuns
				}
				j.poll(context.Background(), api)
				now = now.Add(postLandScheduleInterval)
			}
			if tc.restart {
				j2 := scheduleTestJudge(t, bd, &now)
				j2.path = j.path
				j2.poll(context.Background(), api)
			}
			if tc.wantMaxPage > 0 && api.maxPage != tc.wantMaxPage {
				t.Errorf("runs API asked for page %d, want %d", api.maxPage, tc.wantMaxPage)
			}
			all, err := bd.List(beads.ListOptions{Status: "all", Label: landworker.LabelPostLandIntegrationRed, Priority: -1})
			var open []*beads.Issue
			closed := 0
			for _, is := range all {
				if is.Status == "closed" {
					closed++
				} else if is.Status == "open" {
					open = append(open, is)
				}
			}
			if err != nil || len(open) != tc.wantFiled || closed != tc.wantClosed {
				t.Fatalf("open %d closed %d (err %v), want %d and %d", len(open), closed, err, tc.wantFiled, tc.wantClosed)
			}
			for _, is := range open {
				cs, err := bd.Comments(is.ID)
				if err != nil || len(cs) != tc.wantComments {
					t.Errorf("bead %s has %d comments (err %v), want %d", is.ID, len(cs), err, tc.wantComments)
				}
			}
			for _, want := range tc.wantDetail {
				if len(open) == 0 || !strings.Contains(open[0].Description, want) {
					t.Errorf("bead description lacks %q", want)
				}
			}
			for _, bad := range tc.wantNoDetail {
				if len(open) > 0 && strings.Contains(open[0].Description, bad) {
					t.Errorf("bead description holds %q", bad)
				}
			}
			if tc.wantLoadErr {
				if _, err := j.load(); err == nil {
					t.Fatal("the state file reads, want its parse error")
				}
				if snap, ok := j.snapshot(); !ok || !strings.HasPrefix(snap.ReadError, "reading the state:") {
					t.Errorf("snapshot reads %q (polled %v), want a state read error", snap.ReadError, ok)
				}
				if got, err := os.ReadFile(j.path); err != nil || string(got) != tc.state {
					t.Errorf("the unreadable state file is %q (err %v), want it left as %q", got, err, tc.state)
				}
				return
			}
			rec, err := j.load()
			if err != nil {
				t.Fatalf("reading the state: %v", err)
			}
			if rec.RunID != tc.wantRunID || (rec.ReadError != "") != tc.wantReadError || (rec.FileError != "") != tc.wantFileError {
				t.Errorf("recorded run %d read error %q file error %q, want run %d, read error set=%v, file error set=%v",
					rec.RunID, rec.ReadError, rec.FileError, tc.wantRunID, tc.wantReadError, tc.wantFileError)
			}
		})
	}
}

func TestPostLandScheduleStatePath(t *testing.T) {
	t.Parallel()
	const want = "/town/.runtime/red-main/gastown+integration-schedule.json"
	if got := postLandScheduleStatePath("/town", "gastown"); got != want {
		t.Fatalf("scheduled state path = %q, want %q", got, want)
	}
}

// TestPostLandScheduleReadsAtMostOncePerInterval: a poll under the interval reads nothing; the one at it reads again.
func TestPostLandScheduleReadsAtMostOncePerInterval(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)
	api := &scheduleTestAPI{}
	j := scheduleTestJudge(t, beadsfake.New(), &now)
	j.poll(context.Background(), api)
	now = now.Add(postLandScheduleInterval - time.Second)
	j.poll(context.Background(), api)
	now = now.Add(time.Second)
	j.poll(context.Background(), api)
	if api.lists != 2 {
		t.Fatalf("%d reads over two intervals, want 2", api.lists)
	}
}

// TestPostLandScheduleIsWiredIntoTheRigWorker: the built landing worker's scheduled poll reads through
// the watcher the runner set returns for the rig.
func TestPostLandScheduleIsWiredIntoTheRigWorker(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	rigPath := promoteRigConfig(t, townRoot, "gastown", filepath.Join(t.TempDir(), "promote-gastown.key"))
	writeRigsJSON(t, townRoot, []string{"gastown"})
	postLandIntegrationSettingsTestWrite(t, rigPath, `{"type":"rig-settings","version":1,"merge_queue":{"post_land_integration_status_context":"ci / integration (push)"}}`)
	d := newForgejoPromoteDaemon(t, townRoot, "")
	w, err := d.newRigLandingWorker("gastown")
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	if w.ScheduledPoll == nil {
		t.Fatal("the built worker carries no scheduled poll, so no scheduled run is judged")
	}
	if d.postLandIntegrationRunners.schedule("gastown") == nil {
		t.Fatal("the runner set holds no scheduled-run watcher for the rig")
	}
	// The poll reads the client the set holds when it runs, so a fake one shows
	// that the poll reads through the watcher the set returns.
	api := &scheduleTestAPI{}
	d.postLandIntegrationRunners.setClient("gastown", api)
	w.ScheduledPoll(context.Background())
	if _, polled := d.postLandIntegrationRunners.schedule("gastown").snapshot(); !polled || api.lists != 1 {
		t.Fatalf("the scheduled poll made %d list calls, and the set's watcher polled %v; want one call through the set's watcher", api.lists, polled)
	}
}

// scheduleFixture is one rig's judge over the fakes, with the clock it reads.
type scheduleFixture struct {
	t   *testing.T
	api *scheduleTestAPI
	bd  *scheduleBeads
	j   *postLandSchedule
	now time.Time
}

// newScheduleFixture is a rig's judge over one failed scheduled run whose log is red, at 01:00.
func newScheduleFixture(t *testing.T) *scheduleFixture {
	t.Helper()
	f := &scheduleFixture{
		t:   t,
		api: &scheduleTestAPI{runs: []forgejo.ActionRun{scheduleRun(10, forgejo.RunStatusFailure, "schedule")}, log: scheduleRedLog},
		bd:  &scheduleBeads{Fake: beadsfake.New()},
		now: time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC),
	}
	f.j = scheduleTestJudge(t, f.bd, &f.now)
	return f
}

// schedulePoll is one poll of a snapshot row: before changes the fakes or the state file first,
// and then the snapshot and the fakes must read as given.
type schedulePoll struct {
	before    func(f *scheduleFixture)
	wantRead  string // the snapshot's ReadError prefix; "" for none
	wantFile  bool   // the snapshot's FileError is set
	wantOpen  int    // open red beads after the poll
	wantLists int    // ListRuns calls so far
}

// stateOnDisk is the state file's content, "a directory" at a directory, or "missing".
func stateOnDisk(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "missing"
	}
	if err != nil {
		t.Fatal(err)
	}
	if info.IsDir() {
		return "a directory"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// openRedBeads counts the open beads the red-run filing wrote.
func openRedBeads(t *testing.T, bd *scheduleBeads) int {
	t.Helper()
	all, err := bd.List(beads.ListOptions{Status: "all", Label: landworker.LabelPostLandIntegrationRed, Priority: -1})
	if err != nil {
		t.Fatalf("listing the red beads: %v", err)
	}
	open := 0
	for _, is := range all {
		if is.Status == "open" {
			open++
		}
	}
	return open
}

// TestPostLandScheduleErrorsReadThroughSnapshot: each poll's errors are read through snapshot, the record
// the attention items read, and a state file that cannot be read is left as it is.
func TestPostLandScheduleErrorsReadThroughSnapshot(t *testing.T) {
	t.Parallel()
	createFails := func(n int) func(*scheduleFixture) {
		return func(f *scheduleFixture) { f.bd.failCreate = n }
	}
	writeFails := func(f *scheduleFixture) {
		f.j.write = func(string, any) error { return errors.New("state directory is read-only") }
	}
	writeWorks := func(f *scheduleFixture) { f.j.write = atomicfile.EnsureDirAndWriteJSON }
	listFails := func(f *scheduleFixture) { f.api.listErr = errors.New("forgejo returned 500") }
	listWorks := func(f *scheduleFixture) { f.api.listErr = nil }
	// putGoodState puts an empty state file back in place of a corrupt file or a directory.
	putGoodState := func(f *scheduleFixture) {
		if err := os.Remove(f.j.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(f.j.path, []byte("{}"), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		state string // the state file before the first poll, "" for none
		dir   bool   // a directory at the state path instead
		polls []schedulePoll
	}{
		{name: "corrupt state file judges nothing and is left as it is", state: "{not json", polls: []schedulePoll{
			{wantRead: "reading the state:"},
			{before: putGoodState, wantOpen: 1, wantLists: 1},
		}},
		{name: "a directory at the state path judges nothing and is left as it is", dir: true, polls: []schedulePoll{
			{wantRead: "reading the state:"},
			{before: putGoodState, wantOpen: 1, wantLists: 1},
		}},
		{name: "a failing state write is held until a write lands", polls: []schedulePoll{
			{before: writeFails, wantRead: "writing the state:", wantOpen: 1, wantLists: 1},
			{before: writeWorks, wantOpen: 1, wantLists: 2},
		}},
		{name: "a ListRuns error after a failed filing keeps file_error", polls: []schedulePoll{
			{before: createFails(-1), wantFile: true, wantLists: 1},
			{before: listFails, wantRead: "forgejo returned 500", wantFile: true, wantLists: 2},
		}},
		{name: "a success-log read error after a failed filing clears file_error", polls: []schedulePoll{
			{before: createFails(-1), wantFile: true, wantLists: 1},
			{before: func(f *scheduleFixture) {
				f.api.runs = []forgejo.ActionRun{scheduleRun(10, forgejo.RunStatusFailure, "schedule"), scheduleRun(11, forgejo.RunStatusSuccess, "schedule")}
				f.api.logErr = errors.New("log gone")
			}, wantRead: "reading the log of run 11", wantLists: 2},
		}},
		{name: "a clean pass clears both errors", polls: []schedulePoll{
			{before: createFails(-1), wantFile: true, wantLists: 1},
			{before: listFails, wantRead: "forgejo returned 500", wantFile: true, wantLists: 2},
			{before: func(f *scheduleFixture) { listWorks(f); createFails(0)(f) }, wantOpen: 1, wantLists: 3},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newScheduleFixture(t)
			if tc.dir {
				if err := os.Mkdir(f.j.path, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tc.state != "" {
				if err := os.WriteFile(f.j.path, []byte(tc.state), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for i, p := range tc.polls {
				if p.before != nil {
					p.before(f)
				}
				onDisk := stateOnDisk(t, f.j.path)
				f.j.poll(context.Background(), f.api)
				f.now = f.now.Add(postLandScheduleInterval)
				snap, polled := f.j.snapshot()
				if !polled {
					t.Fatalf("poll %d left no snapshot", i)
				}
				if p.wantRead == "" && snap.ReadError != "" || p.wantRead != "" && !strings.HasPrefix(snap.ReadError, p.wantRead) {
					t.Errorf("poll %d: read error %q, want prefix %q", i, snap.ReadError, p.wantRead)
				}
				if (snap.FileError != "") != p.wantFile {
					t.Errorf("poll %d: file error %q, want set=%v", i, snap.FileError, p.wantFile)
				}
				if open := openRedBeads(t, f.bd); open != p.wantOpen {
					t.Errorf("poll %d: %d open red beads, want %d", i, open, p.wantOpen)
				}
				if f.api.lists != p.wantLists {
					t.Errorf("poll %d: %d ListRuns calls, want %d", i, f.api.lists, p.wantLists)
				}
				if strings.HasPrefix(p.wantRead, "reading the state:") && stateOnDisk(t, f.j.path) != onDisk {
					t.Errorf("poll %d: the unreadable state file changed from %q to %q", i, onDisk, stateOnDisk(t, f.j.path))
				}
			}
		})
	}
}
