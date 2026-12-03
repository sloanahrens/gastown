package polecat

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
	"github.com/steveyegge/gastown/internal/tmux/tmuxfake"
	"github.com/steveyegge/gastown/internal/util"
)

// polecatDB is one beads database as the Manager sees it: a beadsfake
// database plus the merge-request helper polecatBeads adds, reduced to the
// Client operations *beads.Beads performs. It records the sites the manager
// opened it for and every write.
type polecatDB struct {
	*beadsfake.Fake

	mu sync.Mutex
	// err, when set, fails every read and write: a rig with no database, or
	// no bd installed.
	err error
	// createErr, when set, fails agent-bead creation only.
	createErr error
	// hidden agent beads read as not found (a bead that cannot be read).
	hidden map[string]bool
	// agents holds the fields setAgent wrote for each agent bead, keyed by ID,
	// so a later edit keeps the fields it does not change.
	agents  map[string]*beads.AgentFields
	sites   []beadsSite
	updates []string // "<id>" per Update, in order
	reads   int      // Show, List and assignee reads
}

func newPolecatDB() *polecatDB {
	return &polecatDB{Fake: beadsfake.New(), hidden: map[string]bool{}, agents: map[string]*beads.AgentFields{}}
}

// noDatabaseErr is what the real bd says, with exit 1, to any call in a
// directory with no beads database.
var noDatabaseErr = errors.New("Error: no beads database found\nHint: run 'bd where' to inspect the resolved workspace, or 'bd init' to create a new database")

// newNoDatabaseDB is a rig with no beads database, what a test with no bd set
// up used to reach through the real bd on PATH.
func newNoDatabaseDB() *polecatDB {
	db := newPolecatDB()
	db.err = noDatabaseErr
	return db
}

// newMissingDB is a host with no bd installed.
func newMissingDB() *polecatDB {
	db := newPolecatDB()
	db.err = beads.ErrNotInstalled
	return db
}

// open is the manager's opener: it records the site and hands out db.
func (db *polecatDB) open(site beadsSite) polecatStore {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.sites = append(db.sites, site)
	return db
}

func (db *polecatDB) openedSites() []beadsSite {
	db.mu.Lock()
	defer db.mu.Unlock()
	return append([]beadsSite(nil), db.sites...)
}

func (db *polecatDB) updated() []string {
	db.mu.Lock()
	defer db.mu.Unlock()
	return append([]string(nil), db.updates...)
}

func (db *polecatDB) readCount() int {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.reads
}

func (db *polecatDB) read() {
	db.mu.Lock()
	db.reads++
	db.mu.Unlock()
}

func (db *polecatDB) Show(id string) (*beads.Issue, error) {
	db.read()
	if db.err != nil {
		return nil, db.err
	}
	// A hidden bead is one that could not be read at all (forgetAgent), so
	// every read of it — the agent bead lookup's Show included — misses it.
	if db.isHidden(id) {
		return nil, fmt.Errorf("%s: %w", id, beads.ErrNotFound)
	}
	return db.Fake.Show(id)
}

func (db *polecatDB) List(opts beads.ListOptions) ([]*beads.Issue, error) {
	db.read()
	if db.err != nil {
		return nil, db.err
	}
	issues, err := db.Fake.List(opts)
	if err != nil {
		return nil, err
	}
	out := make([]*beads.Issue, 0, len(issues))
	for _, issue := range issues {
		if !db.isHidden(issue.ID) {
			out = append(out, issue)
		}
	}
	return out, nil
}

func (db *polecatDB) ListByAssignee(assignee string) ([]*beads.Issue, error) {
	db.read()
	if db.err != nil {
		return nil, db.err
	}
	return db.Fake.ListByAssignee(assignee)
}

func (db *polecatDB) GetAssignedIssue(assignee string) (*beads.Issue, error) {
	db.read()
	if db.err != nil {
		return nil, db.err
	}
	return db.Fake.GetAssignedIssue(assignee)
}

func (db *polecatDB) ListIssueStatuses(statuses ...beads.IssueStatus) ([]*beads.Issue, error) {
	db.read()
	if db.err != nil {
		return nil, db.err
	}
	return db.Fake.ListIssueStatuses(statuses...)
}

func (db *polecatDB) Update(id string, opts beads.UpdateOptions) error {
	if db.err != nil {
		return db.err
	}
	db.mu.Lock()
	db.updates = append(db.updates, id)
	db.mu.Unlock()
	return db.Fake.Update(id, opts)
}

func (db *polecatDB) ReleaseIfAssignee(id, expected string) (bool, error) {
	if db.err != nil {
		return false, db.err
	}
	return db.Fake.ReleaseIfAssignee(id, expected)
}

func (db *polecatDB) RecordReassignment(id, from, to, requester string, branches []string) error {
	if db.err != nil {
		return db.err
	}
	return beads.RecordReassignmentIn(db.Fake, id, from, to, requester, branches)
}

func (db *polecatDB) FindMRForBranchAny(branch string) (*beads.Issue, error) {
	return db.findMR(branch, false)
}

func (db *polecatDB) findMR(branch string, skipClosed bool) (*beads.Issue, error) {
	mrs, err := db.List(beads.ListOptions{Label: "gt:merge-request", Status: "all", Priority: -1})
	if err != nil {
		return nil, err
	}
	for _, mr := range mrs {
		if skipClosed && mr.Status == "closed" {
			continue
		}
		if strings.HasPrefix(mr.Description, "branch: "+branch+"\n") {
			return mr, nil
		}
	}
	return nil, nil
}

// Create is where the agent-bead free functions' creates land: they run over
// Client.Create, so a store that cannot write reports it here.
func (db *polecatDB) Create(opts beads.CreateOptions) (*beads.Issue, error) {
	if db.err != nil {
		return nil, db.err
	}
	if db.createErr != nil && isAgentBeadCreate(opts) {
		return nil, db.createErr
	}
	return db.Fake.Create(opts)
}

// isAgentBeadCreate reports whether opts creates an agent bead: the gt:agent
// label is what identifies one (see beads.IsAgentBead).
func isAgentBeadCreate(opts beads.CreateOptions) bool {
	for _, label := range opts.Labels {
		if label == "gt:agent" {
			return true
		}
	}
	return false
}

func (db *polecatDB) isHidden(id string) bool {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.hidden[id]
}

// setAgent writes agent bead id, creating it when missing: edit changes the
// fields of what is there. The tests that remain on setAgent are the ones
// proving the seat readers' bead fallback, so the fixture keeps writing the
// bead. The authoritative fields come from the agents map, not from the bead,
// so a bead created outside setAgent is not read. A new bead is a clean
// polecat in its idle resting state.
func (db *polecatDB) setAgent(t testing.TB, id string, edit func(*beads.AgentFields)) {
	t.Helper()
	db.mu.Lock()
	fields := db.agents[id]
	if fields == nil {
		fields = &beads.AgentFields{RoleType: "polecat", AgentState: "idle", CleanupStatus: "clean"}
		db.agents[id] = fields
	}
	db.mu.Unlock()
	if edit != nil {
		edit(fields)
	}
	title := "agent"
	if existing, err := db.Fake.Show(id); err == nil {
		title = existing.Title
	}
	description := agentDescription(title, fields)
	if _, err := db.Fake.Show(id); err != nil {
		if _, err := db.Fake.Create(beads.CreateOptions{ID: id, Title: title, Description: description, Labels: []string{"gt:agent"}, Priority: -1}); err != nil {
			t.Fatalf("create agent bead %s: %v", id, err)
		}
	} else if err := db.Fake.Update(id, beads.UpdateOptions{Description: &description}); err != nil {
		t.Fatalf("update agent bead %s: %v", id, err)
	}
	db.mu.Lock()
	delete(db.hidden, id)
	db.mu.Unlock()
}

// agentDescription renders f as the description lines an agent-bead reader
// parses: the title, a blank line, then role_type and agent_state, with every
// other field written only when set. It stands in for the description
// formatter wave 5 deletes, and goes with it then.
func agentDescription(title string, f *beads.AgentFields) string {
	lines := []string{title, "", "role_type: " + f.RoleType, "agent_state: " + f.AgentState}
	for _, p := range [][2]string{
		{"rig", f.Rig}, {"hook_bead", f.HookBead}, {"cleanup_status", f.CleanupStatus},
		{"active_mr", f.ActiveMR}, {"notification_level", f.NotificationLevel},
		{"mode", f.Mode}, {"agent", f.Agent}, {"exit_type", f.ExitType},
		{"mr_id", f.MRID}, {"branch", f.Branch}, {"last_source_issue", f.LastSourceIssue},
		{"completion_time", f.CompletionTime},
	} {
		if p[1] != "" {
			lines = append(lines, p[0]+": "+p[1])
		}
	}
	if f.MRFailed {
		lines = append(lines, "mr_failed: true")
	}
	if f.PushFailed {
		lines = append(lines, "push_failed: true")
	}
	return strings.Join(lines, "\n")
}

// settleAgent puts agent bead id in the resting state of a polecat whose
// spawn finished: idle, clean, nothing hooked, working on branch.
func (db *polecatDB) settleAgent(t testing.TB, id, branch string) {
	t.Helper()
	db.setAgent(t, id, func(f *beads.AgentFields) {
		f.AgentState, f.CleanupStatus, f.HookBead, f.ActiveMR, f.Branch = "idle", "clean", "", "", branch
	})
}

// forgetAgent makes agent bead id unreadable, as a bead that could not be
// read at all.
func (db *polecatDB) forgetAgent(id string) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.hidden[id] = true
}

// settleSeat writes name's resting clean intent record: a clean turn end.
// The work-state gate reads the record alone, so a seat settled only on its
// agent bead reads as no facts and fails closed. The turn state is
// awaiting-gate, the one loadFromBeads leaves Idle (it maps only done to
// StateDone), so a settled seat keeps the idle reuse path.
func settleSeat(t *testing.T, m *Manager, name string) {
	t.Helper()
	seatrecord.Write(t, m.townRoot, m.rig.Name, name, seatrecord.Fields{AgentState: "awaiting-gate", CleanupStatus: "clean"})
}

// writeSeatAndSandbox writes the intent-record facts and the sandbox branch a
// workstate reader now reads, standing in for the retired agent bead. An empty
// branch writes no sandbox record.
func writeSeatAndSandbox(t *testing.T, m *Manager, name, agent, branch, hook, lastWork string) {
	t.Helper()
	seatrecord.Write(t, m.townRoot, m.rig.Name, name, seatrecord.Fields{
		AgentState: "done", CleanupStatus: "clean", HookBead: hook,
		Agent: agent, LastSourceIssue: lastWork,
	})
	if branch == "" {
		return
	}
	if err := session.WriteSandboxRecord(m.townRoot, session.SandboxRecord{
		Session: m.sessionName(name), Rig: m.rig.Name, Polecat: name, Branch: branch,
	}); err != nil {
		t.Fatalf("writing the sandbox record for %s: %v", name, err)
	}
}

// idleSeatNames is the name of every seat IdlePolecats yields, in order.
func idleSeatNames(t *testing.T, mgr *Manager) []string {
	t.Helper()
	seats, err := mgr.IdlePolecats()
	if err != nil {
		t.Fatalf("IdlePolecats: %v", err)
	}
	var names []string
	for p := range seats {
		names = append(names, p.Name)
	}
	return names
}

// newTestManager is NewManager with db as the bead store (nil for a real bd),
// a fake tmux when tm is non-nil, and git answered by w (a fresh, empty world
// when nil). Nothing it builds reads PATH, reaches a tmux server or runs git.
//
// With a fake store, the rig's own config reads (the rig identity bead) go to
// it too, and when the rig's beads directory exists the types sentinel is
// written there: beads.EnsureCustomTypes runs bd itself unless the sentinel
// says the custom types are already configured.
func newTestManager(r *rig.Rig, w *world, tm sessionProbe, db *polecatDB) *Manager {
	var open func(beadsSite) polecatStore
	if db != nil {
		open = db.open
		if r.IdentityBeads == nil {
			r.IdentityBeads = db
		}
		markTypesConfigured(beads.ResolveBeadsDir(r.Path))
	}
	if w == nil {
		w = newWorld()
	}
	m := newManager(r, w.repo(r.Path), tm, open)
	m.gits = w.opener()
	// util.CheckDiskSpace reads statfs only on every OS (APFS purgeable space
	// is not counted on macOS, which gt no longer supports for spawns), so
	// the fake reports OK.
	m.diskSpace = func(string) (util.DiskSpaceLevel, string, error) { return util.DiskSpaceOK, "", nil }
	return m
}

// markTypesConfigured writes the custom-types sentinel into an existing
// beads directory.
func markTypesConfigured(beadsDir string) {
	if info, err := os.Stat(beadsDir); err != nil || !info.IsDir() {
		return
	}
	_ = os.WriteFile(filepath.Join(beadsDir, ".gt-types-configured"), []byte(beads.TypeConfigSentinelValue()+"\n"), 0o644)
}

// fakeProbe is a tmux for the Manager: tmuxfake's sessions, plus the agent
// liveness and pane pid answers isSessionProcessDead asks for.
type fakeProbe struct {
	*tmuxfake.Server

	mu       sync.Mutex
	alive    map[string]bool
	aliveErr error
	probed   []string
	pids     map[string]string
}

// testEpoch is the fixed start of every fake clock in this package.
var testEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func newFakeProbe() *fakeProbe {
	return &fakeProbe{
		Server: tmuxfake.New(clockwork.NewFakeClockAt(testEpoch)),
		alive:  map[string]bool{},
		pids:   map[string]string{},
	}
}

func (f *fakeProbe) IsAgentAliveChecked(session string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.probed = append(f.probed, session)
	if f.aliveErr != nil {
		return false, f.aliveErr
	}
	return f.alive[session], nil
}

func (f *fakeProbe) GetPanePID(target string) (string, error) {
	if ok, _ := f.HasSession(target); !ok {
		return "", fmt.Errorf("can't find pane: %s", target)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pids[target], nil
}

func (f *fakeProbe) setPanePID(session, pid string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pids[session] = pid
}

func (f *fakeProbe) setAlive(session string, alive bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.alive[session] = alive
}

func (f *fakeProbe) probedSessions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.probed...)
}

// driveClock advances clk by step every time a goroutine blocks on it, until
// done delivers a value. It fails the test if nothing blocks within 10 s.
func driveClock[T any](t *testing.T, clk *clockwork.FakeClock, step time.Duration, done <-chan T) T {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		blocked := make(chan error, 1)
		go func() { blocked <- clk.BlockUntilContext(ctx, 1) }()
		select {
		case v := <-done:
			return v
		case err := <-blocked:
			if err != nil {
				t.Fatalf("nothing blocked on the fake clock: %v", err)
			}
			clk.Advance(step)
		}
	}
}
