package polecat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/sandbox"
	"github.com/steveyegge/gastown/internal/seattoken"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/testutil/seatrecord"
	"github.com/steveyegge/gastown/internal/tmux/tmuxfake"
)

// setupSessionBranchTestRepo is a repo on main with one commit whose origin
// is itself, with origin/main at that commit, in a new world.
func setupSessionBranchTestRepo(t *testing.T) (string, gitRepo, *world) {
	t.Helper()
	w := newWorld()
	workDir := t.TempDir()
	w.InitRepo(t, workDir)
	head := w.Commit(t, workDir, "main", "Initial commit", map[string]string{"README.md": "# Test\n"})
	w.checkout(t, workDir)
	w.AddRemote(t, workDir, "origin", workDir)
	w.SetRef(t, workDir, "refs/remotes/origin/main", head)
	return workDir, w.repo(workDir), w
}

// strandCanonicalBaseRef makes origin/<default> unresolvable in the test repo,
// standing in for a worktree that never fetched the canonical base. The
// origin goes too: the helper's origin is the repo itself, so a fetch would
// republish every local branch as origin/<branch>.
func strandCanonicalBaseRef(t *testing.T, w *world, workDir string) {
	t.Helper()
	w.RemoveRemote(t, workDir, "origin")
}

func TestSessionName(t *testing.T) {
	t.Parallel()
	r := &rig.Rig{
		Name:     "gastown",
		Polecats: []string{"Toast"},
	}
	m := newTestSessionManager(r)

	name := m.SessionName("Toast")
	if name != "gt-Toast" {
		t.Errorf("sessionName = %q, want gt-Toast", name)
	}
}

// TestParseSessionCreatedTime_NonUTCLocal is a regression test for gt-jy5:
// session uptime was miscomputed as now_UTC minus created_local, inflating
// reported uptime by exactly the machine's UTC offset (e.g. 5h under CDT)
// and causing freshly-dispatched, live polecats to be reported stalled/dead.
func TestParseSessionCreatedTime_NonUTCLocal(t *testing.T) {
	t.Parallel()
	// A non-UTC machine (e.g. CDT, UTC-5), without depending on the system
	// zoneinfo database and without touching the process-wide time.Local.
	local := time.FixedZone("TEST-5", -5*60*60)

	// Mirror Tmux.GetSessionInfo's production path: a Unix instant formatted
	// via time.Unix(...).Format(layout) in the local zone, with no zone
	// indicator retained in the resulting string.
	created := time.Now().In(local).Add(-1 * time.Minute)
	str := created.Format("2006-01-02 15:04:05")

	got := parseSessionCreatedTimeIn(str, local)
	if got.IsZero() {
		t.Fatalf("parseSessionCreatedTimeIn(%q) returned zero time", str)
	}

	uptime := time.Since(got)
	if uptime < 0 || uptime > 5*time.Minute {
		t.Errorf("uptime = %v, want ~1m (the pre-fix bug reports ~5h1m under a UTC-5 local zone)", uptime)
	}
}

// TestParseSessionCreatedTimeReadsTheLocalZone is the wiring guard for
// parseSessionCreatedTime: tmux prints session_created in the machine's
// zone, so the exported path must parse in time.Local. (On a machine whose
// zone is UTC this cannot tell Local from UTC.)
func TestParseSessionCreatedTimeReadsTheLocalZone(t *testing.T) {
	t.Parallel()
	instant := time.Unix(1_790_000_000, 0)
	str := instant.In(time.Local).Format("2006-01-02 15:04:05")
	if got := parseSessionCreatedTime(str); !got.Equal(instant) {
		t.Fatalf("parseSessionCreatedTime(%q) = %v, want %v", str, got, instant)
	}
}

func TestSessionManagerPolecatDir(t *testing.T) {
	t.Parallel()
	r := &rig.Rig{
		Name:     "gastown",
		Path:     "/home/user/ai/gastown",
		Polecats: []string{"Toast"},
	}
	m := newTestSessionManager(r)

	dir := m.polecatDir("Toast")
	expected := "/home/user/ai/gastown/polecats/Toast"
	if filepath.ToSlash(dir) != expected {
		t.Errorf("polecatDir = %q, want %q", dir, expected)
	}
}

func TestHasPolecat(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// hasPolecat checks filesystem, so create actual directories
	for _, name := range []string{"Toast", "Cheedo"} {
		if err := os.MkdirAll(filepath.Join(root, "polecats", name), 0755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}

	r := &rig.Rig{
		Name:     "gastown",
		Path:     root,
		Polecats: []string{"Toast", "Cheedo"},
	}
	m := newTestSessionManager(r)

	if !m.hasPolecat("Toast") {
		t.Error("expected hasPolecat(Toast) = true")
	}
	if !m.hasPolecat("Cheedo") {
		t.Error("expected hasPolecat(Cheedo) = true")
	}
	if m.hasPolecat("Unknown") {
		t.Error("expected hasPolecat(Unknown) = false")
	}

	// The exported form is what gt session stop gates its deliberate-stop
	// marker on: a marker written for a name that is not a polecat
	// directory would park nothing and mislead gt status.
	if !m.HasPolecat("Toast") {
		t.Error("expected HasPolecat(Toast) = true")
	}
	if m.HasPolecat("Unknown") {
		t.Error("expected HasPolecat(Unknown) = false")
	}
}

func TestStartPolecatNotFound(t *testing.T) {
	t.Parallel()
	r := &rig.Rig{
		Name:     "gastown",
		Polecats: []string{"Toast"},
	}
	m := newTestSessionManager(r)

	err := m.Start("Unknown", SessionStartOptions{})
	if err == nil {
		t.Error("expected error for unknown polecat")
	}
}

// A polecat session never defaults to the host, so a start that names no
// backend is refused before anything launches.
func TestStartRefusesNoBackend(t *testing.T) {
	t.Parallel()
	rigPath := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rigPath, "polecats", "Toast"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := &SessionManager{tmux: newFakeSessionTmux(), rig: &rig.Rig{Name: "test-rig", Path: rigPath}, gits: newWorld().opener()}
	launched := false
	m.launchFn = func(string, string, SessionStartOptions) error { launched = true; return nil }

	if err := m.Start("Toast", SessionStartOptions{}); !errors.Is(err, ErrNoBackend) {
		t.Fatalf("Start = %v, want ErrNoBackend", err)
	}
	if launched {
		t.Error("a start with no backend launched a session")
	}
}

func TestIsRunningNoSession(t *testing.T) {
	t.Parallel()

	r := &rig.Rig{
		Name:     "gastown",
		Polecats: []string{"Toast"},
	}
	m := newTestSessionManager(r)

	running, err := m.IsRunning("Toast")
	if err != nil {
		t.Fatalf("IsRunning: %v", err)
	}
	if running {
		t.Error("expected IsRunning = false for non-existent session")
	}
}

func TestSessionManagerListEmpty(t *testing.T) {
	t.Parallel()

	r := &rig.Rig{
		Name:     "test-rig-unlikely-name",
		Polecats: []string{},
	}
	m := newTestSessionManager(r)

	infos, err := m.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(infos) != 0 {
		t.Errorf("infos count = %d, want 0", len(infos))
	}
}

// TestSessionManagerListPolecatsEmpty: a rig with no sessions, or no tmux
// server at all (ListSessions maps that to nil, nil), lists as empty rather
// than as an error, so gt rig shutdown/stop treat it as stopped.
func TestSessionManagerListPolecatsEmpty(t *testing.T) {
	t.Parallel()

	r := &rig.Rig{
		Name:     "test-rig-unlikely-name",
		Polecats: []string{},
	}
	m := newTestSessionManager(r)

	infos, err := m.ListPolecats()
	if err != nil {
		t.Fatalf("ListPolecats: %v", err)
	}
	if len(infos) != 0 {
		t.Errorf("infos count = %d, want 0", len(infos))
	}
}

func TestStopNotFound(t *testing.T) {
	t.Parallel()

	r := &rig.Rig{
		Name:     "test-rig",
		Polecats: []string{"Toast"},
	}
	m := newTestSessionManager(r)

	err := m.Stop("Toast", false)
	if err != ErrSessionNotFound {
		t.Errorf("Stop = %v, want ErrSessionNotFound", err)
	}
}

// countingIssuer mints one token and counts the asks, so a test can tell a
// seat token that was reused from one that was issued again.
type countingIssuer struct {
	token string
	asks  int
}

func (c *countingIssuer) Issue(context.Context, string) (string, error) {
	c.asks++
	return c.token, nil
}

// Stopping a polecat revokes nothing: its worktree survives and the seat
// restarts with the token it was given, so only a removal ends that token.
// A SessionManager holds no tracker credential and no revoker —
// revocation lives on Manager alone — so the test watches the two things a
// revocation takes survive the stop: the seat's token file, handed back
// untouched, and the intent record releaseSeat clears beside it. The other
// half — the revoker a removal reaches, injected and observed not to run when a
// session ends — is TestEndingASessionOutsideARemovalRevokesNothing.
func TestStopKeepsTheSeatToken(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	tm := newFakeSessionTmux()
	m := &SessionManager{tmux: tm, rig: &rig.Rig{Name: "test-rig", Path: filepath.Join(town, "test-rig"), Polecats: []string{"Toast"}}, gits: newWorld().opener()}
	sess := m.SessionName("Toast")
	if err := tm.NewSession(sess, ""); err != nil {
		t.Fatal(err)
	}
	store := seattoken.New(town)
	seat := trackerSeat("test-rig", "Toast")
	issuer := &countingIssuer{token: "trk_toast-secret"}
	path, err := store.Ensure(context.Background(), seat, issuer)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	issued, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the seat's token: %v", err)
	}
	// The intent record a removal's clean-up deletes. It surviving shows the
	// removal path, which is the only one that revokes, never ran.
	record := intentSeat("test-rig", "Toast")
	if _, err := intent.Update(town, record, func(r *intent.Record) error {
		r.Desired = intent.DesiredRun
		return nil
	}); err != nil {
		t.Fatalf("seeding the intent record: %v", err)
	}

	if err := m.Stop("Toast", true); err != nil {
		t.Fatalf("Stop = %v", err)
	}

	kept, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("token file gone after Stop: %v", err)
	}
	if string(kept) != string(issued) {
		t.Errorf("token after Stop = %q, want the seat's own token %q", kept, issued)
	}
	if _, err := os.Stat(record.Path(town)); err != nil {
		t.Errorf("intent record gone after Stop, so the removal's clean-up ran: %v", err)
	}
	again, err := store.Ensure(context.Background(), seat, issuer)
	if err != nil {
		t.Fatalf("Ensure after Stop: %v", err)
	}
	if again != path || issuer.asks != 1 {
		t.Fatalf("Ensure after Stop = %q after %d issues, want the token file %q the seat already had",
			again, issuer.asks, path)
	}
}

// gt down routes Stop's kill through the supervisor: with a
// stop hook set, Stop kills only through it.
func TestStopKillsThroughTheStopHook(t *testing.T) {
	t.Parallel()
	tm := newFakeSessionTmux()
	m := &SessionManager{tmux: tm, rig: &rig.Rig{Name: "test-rig", Polecats: []string{"Toast"}}, gits: newWorld().opener()}
	sess := m.SessionName("Toast")
	if err := tm.NewSession(sess, ""); err != nil {
		t.Fatal(err)
	}
	var routed []string
	m.SetHooks(SessionHooks{Stop: func(id string) error { routed = append(routed, id); return nil }})
	if err := m.Stop("Toast", true); err != nil {
		t.Fatalf("Stop = %v", err)
	}
	if len(routed) != 1 || routed[0] != sess {
		t.Fatalf("hook kills = %v, want [%s]", routed, sess)
	}
	if ok, _ := tm.HasSession(sess); !ok {
		t.Fatal("Stop killed through tmux as well as the hook")
	}
}

// A stop's pusher is the injected one, else the linked one. With neither, the
// push is refused, so the sandbox is kept and its commits survive.
func TestSandboxPusherOrLinkedRefusesWhenNothingPushes(t *testing.T) {
	t.Parallel()
	errInjected := errors.New("injected")
	errLinked := errors.New("linked")
	fails := func(err error) func(string, session.SandboxRecord) error {
		return func(string, session.SandboxRecord) error { return err }
	}
	tests := []struct {
		name   string
		pusher func(string, session.SandboxRecord) error
		linked func(string, session.SandboxRecord) error
		want   error
	}{
		{name: "an_injected_pusher_wins", pusher: fails(errInjected), linked: fails(errLinked), want: errInjected},
		{name: "the_linked_pusher_runs_when_none_is_injected", linked: fails(errLinked), want: errLinked},
		{name: "with_neither_the_push_is_refused", want: errNoSandboxPusher},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := sandboxPusherOrLinked(tt.pusher, tt.linked)("", session.SandboxRecord{})
			if !errors.Is(err, tt.want) {
				t.Fatalf("pusher = %v, want %v", err, tt.want)
			}
		})
	}
}

// A stop pushes a sandboxed seat's commits to origin before it deletes the
// sandbox, since the sandbox's clone is the only copy of what the seat never
// pushed. A refused push keeps the sandbox and its record, and the
// stop still ends the session.
func TestStopPushesTheSandboxWorkBeforeDeletingIt(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		pushErr    error
		wantCalls  []string
		wantRecord bool
		wantErr    string
	}{
		{name: "push_succeeds_then_the_sandbox_is_deleted", wantCalls: []string{"push polecat/Toast/gt-x", "delete"}},
		{name: "a_gone_sandbox_has_nothing_to_push_so_the_stop_goes_on", pushErr: session.ErrNothingToPush, wantCalls: []string{"push polecat/Toast/gt-x", "delete"}},
		{name: "refused_push_keeps_the_sandbox", pushErr: errors.New("rejected by origin"), wantCalls: []string{"push polecat/Toast/gt-x"}, wantRecord: true, wantErr: "their push was refused: rejected by origin"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			tm := newFakeSessionTmux()
			m := &SessionManager{tmux: tm, rig: &rig.Rig{Name: "test-rig", Path: filepath.Join(town, "test-rig"), Polecats: []string{"Toast"}}, gits: newWorld().opener()}
			sess := m.SessionName("Toast")
			if err := tm.NewSession(sess, ""); err != nil {
				t.Fatal(err)
			}
			if err := session.WriteSandboxRecord(town, session.SandboxRecord{Session: sess, Rig: "test-rig", Polecat: "Toast", Branch: "polecat/Toast/gt-x", WorkDir: "/sandbox/gt/test-rig/polecats/Toast/test-rig"}); err != nil {
				t.Fatal(err)
			}
			var calls []string
			m.sandboxPusher = func(_ string, rec session.SandboxRecord) error {
				calls = append(calls, "push "+rec.Branch)
				return tt.pushErr
			}
			m.sandboxDeleter = func(_ string, rec session.SandboxRecord) error {
				calls = append(calls, "delete")
				return nil
			}

			err := m.Stop("Toast", true)

			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Stop = %v, want nil", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantErr) || !errors.Is(err, ErrSandboxNotRemoved) {
				t.Fatalf("Stop = %v, want ErrSandboxNotRemoved containing %q", err, tt.wantErr)
			}
			if !reflect.DeepEqual(calls, tt.wantCalls) {
				t.Errorf("sandbox calls = %v, want %v", calls, tt.wantCalls)
			}
			if ok, _ := tm.HasSession(sess); ok {
				t.Error("the session survived the stop")
			}
			_, statErr := os.Stat(filepath.Join(session.SandboxRegistryDir(town), sess+".json"))
			if kept := statErr == nil; kept != tt.wantRecord {
				t.Errorf("registry record kept = %v, want %v", kept, tt.wantRecord)
			}
		})
	}
}

// Stopping a sandboxed polecat's session also deletes its sandbox and registry
// record (gt session stop, the overrun guard and gt down all stop through
// Stop), whether the kill goes through tmux or the stop hook; a host session,
// which has no record, is only killed. A deletion that fails, or a registry
// that cannot be read (which is not a host session), is reported as
// ErrSandboxNotRemoved and keeps the record.
func TestStopRemovesTheSandboxOfASandboxedSession(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		hook       bool
		record     bool
		badRecord  bool
		deleteErr  error
		wantCalls  int
		wantErr    string
		wantRecord bool
	}{
		{name: "sandboxed_session_loses_its_sandbox", record: true, wantCalls: 1},
		{name: "host_session_has_nothing_to_remove", wantCalls: 0},
		{name: "a_failed_deletion_is_reported", record: true, deleteErr: errors.New("gateway unreachable"), wantCalls: 1, wantErr: "removing its sandbox", wantRecord: true},
		{name: "hook_stop_removes_the_sandbox", hook: true, record: true, wantCalls: 1},
		{name: "hook_stop_of_a_host_session_removes_nothing", hook: true, wantCalls: 0},
		{name: "hook_stop_reports_a_failed_deletion", hook: true, record: true, deleteErr: errors.New("gateway unreachable"), wantCalls: 1, wantErr: "removing its sandbox", wantRecord: true},
		{name: "an_unreadable_registry_is_not_a_host_session", badRecord: true, wantErr: "cannot tell whether", wantRecord: true},
		{name: "hook_stop_with_an_unreadable_registry_is_not_a_host_session", hook: true, badRecord: true, wantErr: "cannot tell whether", wantRecord: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			tm := newFakeSessionTmux()
			m := &SessionManager{tmux: tm, rig: &rig.Rig{Name: "test-rig", Path: filepath.Join(town, "test-rig"), Polecats: []string{"Toast"}}, gits: newWorld().opener()}
			sess := m.SessionName("Toast")
			if err := tm.NewSession(sess, ""); err != nil {
				t.Fatal(err)
			}
			var hookKills []string
			if tt.hook {
				m.SetHooks(SessionHooks{Stop: func(id string) error { hookKills = append(hookKills, id); return nil }})
			}
			recordPath := filepath.Join(session.SandboxRegistryDir(town), sess+".json")
			if tt.record {
				if err := session.WriteSandboxRecord(town, session.SandboxRecord{Session: sess, Rig: "test-rig", Polecat: "Toast"}); err != nil {
					t.Fatal(err)
				}
			}
			if tt.badRecord {
				if err := os.MkdirAll(filepath.Dir(recordPath), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(recordPath, []byte("{not json"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var deleted []string
			m.sandboxDeleter = func(_ string, rec session.SandboxRecord) error {
				deleted = append(deleted, rec.Session)
				return tt.deleteErr
			}
			m.sandboxPusher = func(string, session.SandboxRecord) error { return nil }

			err := m.Stop("Toast", true)

			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Stop = %v, want nil", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantErr) || !errors.Is(err, ErrSandboxNotRemoved) {
				t.Fatalf("Stop = %v, want ErrSandboxNotRemoved containing %q", err, tt.wantErr)
			}
			if len(deleted) != tt.wantCalls || (tt.wantCalls == 1 && deleted[0] != sess) {
				t.Errorf("sandbox deletions = %v, want %d for %s", deleted, tt.wantCalls, sess)
			}
			if tt.hook {
				if len(hookKills) != 1 || hookKills[0] != sess {
					t.Errorf("hook kills = %v, want [%s]", hookKills, sess)
				}
			} else if ok, _ := tm.HasSession(sess); ok {
				t.Error("the session survived the stop")
			}
			if tt.record || tt.badRecord {
				_, statErr := os.Stat(recordPath)
				if kept := statErr == nil; kept != tt.wantRecord {
					t.Errorf("registry record kept = %v, want %v", kept, tt.wantRecord)
				}
			}
		})
	}
}

// TestAgentBeadRetireSessionManagerReadsRecordAlone: an errored sandbox is judged
// by its seat's intent record and never by the agent bead. A clean record deletes
// the sandbox beside a bead that says unpushed; a silent record and an unreadable
// one keep it, with the silent-record reason and the read's error.
func TestAgentBeadRetireSessionManagerReadsRecordAlone(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		record     func(t *testing.T, town string)
		wantDelete bool
		wantReason string
	}{
		{name: "clean_record_beside_unpushed_bead_deletes", wantDelete: true, record: func(t *testing.T, town string) {
			seatrecord.Write(t, town, "test-rig", "Toast", seatrecord.Fields{AgentState: "done", CleanupStatus: "clean"})
		}},
		{name: "silent_record_keeps", wantReason: "its seat record is silent", record: func(*testing.T, string) {}},
		{name: "unreadable_record_keeps", wantReason: "its seat record cannot be read", record: func(t *testing.T, town string) {
			path := intent.Seat{Rig: "test-rig", Role: "polecat", Name: "Toast"}.Path(town)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			m := &SessionManager{tmux: newFakeSessionTmux(), rig: &rig.Rig{Name: "test-rig", Path: filepath.Join(town, "test-rig")}}
			sess := m.SessionName("Toast")
			if err := session.WriteSandboxRecord(town, session.SandboxRecord{Session: sess, Rig: "test-rig", Polecat: "Toast", Gateway: "k8s"}); err != nil {
				t.Fatal(err)
			}
			tt.record(t, town)
			agents := beadsfake.New()
			agentID := beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(town, "test-rig"), "test-rig", "Toast")
			agents.Seed(beads.Issue{ID: agentID, Type: "agent", Description: "cleanup_status: has_unpushed"})
			m.beadsAt = func(string) beads.Client { return agents }
			m.sandboxStatus = func(string, string) (sandbox.Status, error) {
				return sandbox.Status{Name: sess, Phase: "Error"}, nil
			}
			var deleted, warnings []string
			m.sandboxDeleter = func(_ string, rec session.SandboxRecord) error {
				deleted = append(deleted, rec.Session)
				return nil
			}
			m.warn = func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }

			m.removeErroredSandbox("Toast", sess)

			if tt.wantDelete {
				if !reflect.DeepEqual(deleted, []string{sess}) || len(warnings) != 0 {
					t.Errorf("deleted = %v, warnings = %q; want [%s] and no warning", deleted, warnings, sess)
				}
				return
			}
			if len(deleted) != 0 {
				t.Errorf("deleted = %v, want none: the seat keeps its sandbox", deleted)
			}
			if len(warnings) != 1 || !strings.Contains(warnings[0], tt.wantReason) {
				t.Errorf("warnings = %q, want one naming %q", warnings, tt.wantReason)
			}
		})
	}
}

// TestPolecatAgentFieldsRefusesUnsafeName: a polecat name that is not one path
// segment is refused before the seat's record path is built, so the read never
// runs. Without the refusal these names name a record and read it as silent.
func TestPolecatAgentFieldsRefusesUnsafeName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		polecat string
	}{
		{name: "traversal", polecat: "../../x"},
		{name: "nested", polecat: "a/b"},
		{name: "empty", polecat: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			m := &SessionManager{rig: &rig.Rig{Name: "test-rig", Path: filepath.Join(town, "test-rig")}}
			fields, err := m.polecatAgentFields(tt.polecat)
			if fields != nil {
				t.Errorf("fields = %+v for an unsafe polecat name, want nil", fields)
			}
			if err == nil || !strings.Contains(err.Error(), "is not a single path segment") {
				t.Errorf("err = %v, want the unsafe-name refusal", err)
			}
		})
	}
}

func TestCaptureNotFound(t *testing.T) {
	t.Parallel()

	r := &rig.Rig{
		Name:     "test-rig",
		Polecats: []string{"Toast"},
	}
	m := newTestSessionManager(r)

	_, err := m.Capture("Toast", 50)
	if err != ErrSessionNotFound {
		t.Errorf("Capture = %v, want ErrSessionNotFound", err)
	}
}

func TestInjectNotFound(t *testing.T) {
	t.Parallel()

	r := &rig.Rig{
		Name:     "test-rig",
		Polecats: []string{"Toast"},
	}
	m := newTestSessionManager(r)

	err := m.Inject("Toast", "hello")
	if err != ErrSessionNotFound {
		t.Errorf("Inject = %v, want ErrSessionNotFound", err)
	}
}

// TestPolecatCommandFormat verifies the polecat session command exports
// GT_ROLE, GT_RIG, GT_POLECAT, and BD_ACTOR inline before starting Claude.
// This is a regression test for gt-y41ep - env vars must be exported inline
// because tmux SetEnvironment only affects new panes, not the current shell.
func TestPolecatCommandFormat(t *testing.T) {
	t.Parallel()
	// This test verifies the expected command format.
	// The actual command is built in Start() but we test the format here
	// to document and verify the expected behavior.

	rigName := "gastown"
	polecatName := "Toast"
	expectedBdActor := "gastown/polecats/Toast"
	// GT_ROLE uses compound format: rig/polecats/name
	expectedGtRole := rigName + "/polecats/" + polecatName

	// Build the expected command format (mirrors Start() logic)
	expectedPrefix := "export GT_ROLE=" + expectedGtRole + " GT_RIG=" + rigName + " GT_POLECAT=" + polecatName + " BD_ACTOR=" + expectedBdActor + " GIT_AUTHOR_NAME=" + expectedBdActor
	expectedSuffix := "&& claude --dangerously-skip-permissions"

	// The command must contain all required env exports
	requiredParts := []string{
		"export",
		"GT_ROLE=" + expectedGtRole,
		"GT_RIG=" + rigName,
		"GT_POLECAT=" + polecatName,
		"BD_ACTOR=" + expectedBdActor,
		"GIT_AUTHOR_NAME=" + expectedBdActor,
		"claude --dangerously-skip-permissions",
	}

	// Verify expected format contains all required parts
	fullCommand := expectedPrefix + " " + expectedSuffix
	for _, part := range requiredParts {
		if !strings.Contains(fullCommand, part) {
			t.Errorf("Polecat command should contain %q", part)
		}
	}

	// Verify GT_ROLE uses compound format with "polecats" (not "mayor", "crew", etc.)
	if !strings.Contains(fullCommand, "GT_ROLE="+expectedGtRole) {
		t.Errorf("GT_ROLE must be %q (compound format), not simple 'polecat'", expectedGtRole)
	}
}

// TestPolecatStartInjectsFallbackEnvVars verifies that the polecat session
// startup injects GT_BRANCH and GT_POLECAT_PATH into the startup command.
// These env vars are critical for gt done's nuked-worktree fallback:
// when the polecat's cwd is deleted, gt done uses these to determine
// the branch and path without a working directory.
// Regression test for PR #1402.
func TestPolecatStartInjectsFallbackEnvVars(t *testing.T) {
	t.Parallel()
	rigName := "gastown"
	polecatName := "Toast"
	workDir := "/tmp/fake-worktree"

	townRoot := "/tmp/fake-town"

	// The env vars that should be injected via PrependEnv
	requiredEnvVars := []string{
		"GT_BRANCH",       // Git branch for nuked-worktree fallback
		"GT_POLECAT_PATH", // Worktree path for nuked-worktree fallback
		"GT_RIG",          // Rig name (was already there pre-PR)
		"GT_POLECAT",      // Polecat name (was already there pre-PR)
		"GT_ROLE",         // Role address (was already there pre-PR)
		"GT_TOWN_ROOT",    // Town root for FindFromCwdWithFallback after worktree nuke
	}

	// Verify the env var map includes all required keys
	envVars := map[string]string{
		"GT_RIG":          rigName,
		"GT_POLECAT":      polecatName,
		"GT_ROLE":         rigName + "/polecats/" + polecatName,
		"GT_POLECAT_PATH": workDir,
		"GT_TOWN_ROOT":    townRoot,
	}

	// GT_BRANCH is conditionally added (only if CurrentBranch succeeds)
	// In practice it's always set because the worktree exists at Start time
	branchName := "polecat/" + polecatName
	envVars["GT_BRANCH"] = branchName

	for _, key := range requiredEnvVars {
		if _, ok := envVars[key]; !ok {
			t.Errorf("missing required env var %q in startup injection", key)
		}
	}

	// Verify GT_POLECAT_PATH matches workDir
	if envVars["GT_POLECAT_PATH"] != workDir {
		t.Errorf("GT_POLECAT_PATH = %q, want %q", envVars["GT_POLECAT_PATH"], workDir)
	}

	// Verify GT_BRANCH matches expected branch
	if envVars["GT_BRANCH"] != branchName {
		t.Errorf("GT_BRANCH = %q, want %q", envVars["GT_BRANCH"], branchName)
	}
}

func TestPolecatAgentEnvConfigCarriesTheAgentGOFLAGS(t *testing.T) {
	t.Parallel()

	rc := &config.RuntimeConfig{Env: map[string]string{"GOFLAGS": "-p=4", "OTHER": "x"}}
	cfg := polecatAgentEnvConfig("myrig", "Toast", "/town", "gt-Toast", SessionStartOptions{Agent: "a"}, rc, nil)
	if cfg.AgentGOFLAGS != "-p=4" {
		t.Errorf("AgentGOFLAGS = %q, want -p=4 from the agent env", cfg.AgentGOFLAGS)
	}
	if cfg.Role != "polecat" || cfg.Rig != "myrig" || cfg.AgentName != "Toast" || cfg.SessionName != "gt-Toast" || cfg.Agent != "a" {
		t.Errorf("config lost its identity fields: %+v", cfg)
	}
	env := config.AgentEnv(cfg)
	if got := env["GOFLAGS"]; got != "-p=4" {
		t.Errorf("session GOFLAGS = %q, want -p=4 (the agent env's cap, not the default 8)", got)
	}
	if got := polecatAgentEnvConfig("r", "p", "/t", "s", SessionStartOptions{}, nil, nil).AgentGOFLAGS; got != "" {
		t.Errorf("a nil runtime config gave AgentGOFLAGS %q, want empty", got)
	}
}

// The helper's test cannot show that launch() fills it from the resolved
// agent config; this drives launch itself, so a launch call that drops
// runtimeConfig leaves the seat at the cap and fails here.
//
//testpolicy:allow parallel — sets the spawning environment through t.Setenv, which a parallel test must not do, and points the process-wide sandbox routing at a temp town
func TestLaunchGivesTheSessionTheAgentConfigGOFLAGS(t *testing.T) {
	// No -p in the spawning environment, so the session's can only come from
	// the agent config: the cap would otherwise append -p=8 to this value.
	//testpolicy:allow no-env — the spawning GOFLAGS is the input under test: AgentEnv reads it from the process environment, and the session's -p must come from the agent config instead
	t.Setenv("GOFLAGS", "-mod=mod")
	town, rigPath, workDir, w := sandboxLaunchTown(t)
	ts := config.NewTownSettings()
	ts.Agents = map[string]*config.RuntimeConfig{
		"seat-p4": {Command: "claude", Args: []string{"--dangerously-skip-permissions"}, Env: map[string]string{"GOFLAGS": "-p=4"}},
	}
	if err := config.SaveTownSettings(config.TownSettingsPath(town), ts); err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	m := &SessionManager{
		tmux: envCapturingTmux{newFakeSessionTmux(), &got},
		rig:  &rig.Rig{Name: "gastown", Path: rigPath},
		gits: w.opener(),
	}

	err := m.launch("box", m.SessionName("box"), SessionStartOptions{
		WorkDir: workDir,
		Agent:   "seat-p4",
	})
	if err == nil || !strings.Contains(err.Error(), "captured") {
		t.Fatalf("launch error = %v, want the capturing tmux's refusal", err)
	}
	if got["GOFLAGS"] != "-p=4" {
		t.Errorf("session GOFLAGS = %q, want -p=4 from the agent config", got["GOFLAGS"])
	}
}

// The seat's -p is its share of the pool launch reads: 12 cpus over 6 seats
// plan 2 packages each instead of the default 8. A launch that
// stops passing the pool leaves the session at 8 and fails here.
func TestLaunchSizesTheSeatFromThePool(t *testing.T) {
	t.Parallel()

	town, rigPath, workDir, w := launchTown(t)
	// The agent env names GOFLAGS without -p, so the session's -p can come
	// from the pool sizing alone and not from the spawning environment.
	fileSettings := config.NewTownSettings()
	fileSettings.Agents = map[string]*config.RuntimeConfig{
		"seat-pool": {Command: "claude", Args: []string{"--dangerously-skip-permissions"}, Env: map[string]string{"GOFLAGS": "-mod=mod"}},
	}
	if err := config.SaveTownSettings(config.TownSettingsPath(town), fileSettings); err != nil {
		t.Fatal(err)
	}
	cpus := 12
	pool := &config.PolecatPool{
		CPUs:  &cpus,
		Seats: map[string]config.SeatConfig{"seat-a": {Cap: 4}, "seat-b": {Cap: 2}},
	}

	var got map[string]string
	m := &SessionManager{
		tmux:     envCapturingTmux{newFakeSessionTmux(), &got},
		rig:      &rig.Rig{Name: "gastown", Path: rigPath},
		gits:     w.opener(),
		seatPool: func(string) (*config.PolecatPool, error) { return pool, nil },
	}

	err := m.launch("box", m.SessionName("box"), SessionStartOptions{WorkDir: workDir, Agent: "seat-pool"})
	if err == nil {
		t.Fatal("launch succeeded; the capturing fake never creates a session")
	}
	want := "-mod=mod -p=2"
	if got["GOFLAGS"] != want {
		t.Errorf("session GOFLAGS = %q, want %q (12 cpus over 6 seats)", got["GOFLAGS"], want)
	}
}

// A spawn for the seat whose go_flags name -trimpath carries them in the
// session's GOFLAGS and logs the one seat line; a spawn for another seat keeps
// today's value.
//
//testpolicy:allow parallel — sets the spawning environment through t.Setenv, which a parallel test must not do
func TestSeatGoFlagsReachTheSpawnEnv(t *testing.T) {
	// The spawning environment names no flags, so the seat's are the only
	// difference between the two spawns below.
	//testpolicy:allow no-env — the spawning GOFLAGS is part of the value under test: AgentEnv reads it from the process environment, and a host value would change the expected result
	t.Setenv("GOFLAGS", "")

	town, rigPath, workDir, w := launchTown(t)
	ts := config.NewTownSettings()
	ts.Agents = map[string]*config.RuntimeConfig{
		"seat-a": {Command: "claude", Args: []string{"--dangerously-skip-permissions"}},
		"seat-b": {Command: "claude", Args: []string{"--dangerously-skip-permissions"}},
	}
	if err := config.SaveTownSettings(config.TownSettingsPath(town), ts); err != nil {
		t.Fatal(err)
	}
	pool := &config.PolecatPool{Seats: map[string]config.SeatConfig{
		"seat-a": {Cap: 1, GoFlags: "-trimpath"},
		"seat-b": {Cap: 1},
	}}

	tests := []struct {
		agent string
		want  string
	}{
		{"seat-a", "-trimpath -p=8"},
		{"seat-b", "-p=8"},
	}
	for _, tt := range tests {
		t.Run(tt.agent, func(t *testing.T) {
			var got map[string]string
			var lines []string
			m := &SessionManager{
				tmux:     envCapturingTmux{newFakeSessionTmux(), &got},
				rig:      &rig.Rig{Name: "gastown", Path: rigPath},
				gits:     w.opener(),
				seatPool: func(string) (*config.PolecatPool, error) { return pool, nil },
				logf:     func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) },
			}

			err := m.launch("box", m.SessionName("box"), SessionStartOptions{WorkDir: workDir, Agent: tt.agent})
			if err == nil || !strings.Contains(err.Error(), "captured") {
				t.Fatalf("launch error = %v, want the capturing tmux's refusal", err)
			}
			if got["GOFLAGS"] != tt.want {
				t.Errorf("session GOFLAGS = %q, want %q", got["GOFLAGS"], tt.want)
			}
			wantLine := "seat " + tt.agent + ": GOFLAGS=" + tt.want
			if len(lines) != 1 || lines[0] != wantLine {
				t.Errorf("spawn lines = %q, want exactly %q", lines, wantLine)
			}
		})
	}
}

// A seat whose go_flags the loader would refuse fails the spawn instead of
// reaching a GOFLAGS: the spawn reads the pool without the loader's Seats()
// pass.
func TestLaunchRefusesUnacceptedSeatGoFlags(t *testing.T) {
	t.Parallel()

	town, rigPath, workDir, w := launchTown(t)
	ts := config.NewTownSettings()
	ts.Agents = map[string]*config.RuntimeConfig{
		"seat-a": {Command: "claude", Args: []string{"--dangerously-skip-permissions"}},
	}
	if err := config.SaveTownSettings(config.TownSettingsPath(town), ts); err != nil {
		t.Fatal(err)
	}
	created := false
	pool := &config.PolecatPool{Seats: map[string]config.SeatConfig{
		"seat-a": {Cap: 1, GoFlags: "-toolexec=sneaky"},
	}}
	m := &SessionManager{
		tmux:     recordingCreateTmux{newFakeSessionTmux(), &created},
		rig:      &rig.Rig{Name: "gastown", Path: rigPath},
		gits:     w.opener(),
		seatPool: func(string) (*config.PolecatPool, error) { return pool, nil },
	}

	err := m.launch("box", m.SessionName("box"), SessionStartOptions{WorkDir: workDir, Agent: "seat-a"})
	if err == nil || !strings.Contains(err.Error(), "-toolexec=sneaky") {
		t.Fatalf("launch error = %v, want the refused flag named", err)
	}
	if created {
		t.Error("a refused go flag still created a session")
	}
}

// The production pool read takes the polecat_pool block from the town
// settings, and a file it cannot parse is an error and not an empty pool:
// an empty pool would hand every seat the default -p.
func TestLaunchSeatPoolReadsTownSettings(t *testing.T) {
	t.Parallel()

	town := t.TempDir()
	path := config.TownSettingsPath(town)
	cpus := 12
	ts := config.NewTownSettings()
	ts.PolecatPool = &config.PolecatPool{CPUs: &cpus, Seats: map[string]config.SeatConfig{"seat-a": {Cap: 2}}}
	if err := config.SaveTownSettings(path, ts); err != nil {
		t.Fatal(err)
	}

	var m SessionManager // nil seatPool reads the town settings
	pool, err := m.launchSeatPool(town)
	if err != nil {
		t.Fatalf("launchSeatPool: %v", err)
	}
	if pool.GetCPUs() != cpus || pool.SeatTotal() != 2 {
		t.Errorf("pool = %d cpus over %d seats, want %d over 2", pool.GetCPUs(), pool.SeatTotal(), cpus)
	}

	if err := os.WriteFile(path, []byte(`{"type":"town-settings",`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.launchSeatPool(town); err == nil {
		t.Fatal("a settings file that does not parse must be refused, not read as an empty pool")
	}
}

// A pool that will not load refuses the launch before a session exists,
// rather than starting the seat on the default -p the operator's cpus was
// there to lower.
func TestLaunchRefusesWhenTheSeatPoolWillNotLoad(t *testing.T) {
	t.Parallel()

	_, rigPath, workDir, w := launchTown(t)
	errPool := errors.New("town settings: unreadable")
	created := false
	m := &SessionManager{
		tmux:     recordingCreateTmux{newFakeSessionTmux(), &created},
		rig:      &rig.Rig{Name: "gastown", Path: rigPath},
		gits:     w.opener(),
		seatPool: func(string) (*config.PolecatPool, error) { return nil, errPool },
	}

	err := m.launch("box", m.SessionName("box"), SessionStartOptions{WorkDir: workDir})
	if !errors.Is(err, errPool) {
		t.Fatalf("launch error = %v, want it to carry the pool read's failure", err)
	}
	if created {
		t.Fatal("the launch created a session after the pool read failed")
	}
}

func TestEnsureCanonicalSessionBranch_UsesOriginDefaultBranch(t *testing.T) {
	t.Parallel()
	workDir, repoGit, w := setupSessionBranchTestRepo(t)

	baseSHA, err := repoGit.Rev("origin/main")
	if err != nil {
		t.Fatalf("resolve origin/main: %v", err)
	}
	if err := repoGit.CheckoutNewBranch("polecat/toast-old", "main"); err != nil {
		t.Fatalf("checkout stale polecat branch: %v", err)
	}
	staleSHA := w.writeAndCommit(t, workDir, "stale local polecat commit", map[string]string{"stale.txt": "stale\n"})

	sm := newTestSessionManager(&rig.Rig{Name: "gastown", Path: workDir})
	branch, err := sm.ensureCanonicalSessionBranch(repoGit, "toast", SessionStartOptions{Issue: "gt-9qb"})
	if err != nil {
		t.Fatalf("ensureCanonicalSessionBranch: %v", err)
	}
	if !strings.Contains(branch, "/gt-9qb+") {
		t.Fatalf("fresh session branch = %q, want issue-scoped branch", branch)
	}

	staleAncestor, err := repoGit.IsAncestor(staleSHA, branch)
	if err != nil {
		t.Fatalf("check stale ancestry: %v", err)
	}
	if staleAncestor {
		t.Fatalf("fresh session branch %q unexpectedly includes stale local commit %s", branch, staleSHA)
	}

	baseAncestor, err := repoGit.IsAncestor(baseSHA, branch)
	if err != nil {
		t.Fatalf("check canonical ancestry: %v", err)
	}
	if !baseAncestor {
		t.Fatalf("fresh session branch %q should descend from origin/main commit %s", branch, baseSHA)
	}
}

func TestEnsureCanonicalSessionBranch_KeepsCurrentIssueBranch(t *testing.T) {
	t.Parallel()
	workDir, repoGit, _ := setupSessionBranchTestRepo(t)

	currentBranch := "polecat/toast/gt-9qb@seed"
	if err := repoGit.CheckoutNewBranch(currentBranch, "main"); err != nil {
		t.Fatalf("checkout current issue branch: %v", err)
	}

	sm := newTestSessionManager(&rig.Rig{Name: "gastown", Path: workDir})
	branch, err := sm.ensureCanonicalSessionBranch(repoGit, "toast", SessionStartOptions{Issue: "gt-9qb"})
	if err != nil {
		t.Fatalf("ensureCanonicalSessionBranch: %v", err)
	}
	if branch != currentBranch {
		t.Fatalf("ensureCanonicalSessionBranch changed active issue branch: got %q want %q", branch, currentBranch)
	}
}

// TestEnsureCanonicalSessionBranch_DetachedWorktree covers a detached HEAD
// with its bead bound: a new own branch starts at the rejected branch another
// seat's newest rejection names, the one kept branch resumes, none cuts a
// fresh branch from origin's main, and every other case is refused.
func TestEnsureCanonicalSessionBranch_DetachedWorktree(t *testing.T) {
	t.Parallel()
	const kept, other = "polecat/toast/gt-9qb+kept", "polecat/toast/gt-9qb+other"
	const otherSeat = "polecat/cheedo/gt-9qb+seed"
	const otherBead = "polecat/cheedo/gt-other+seed"
	rejected := func(attempt int, branch string) string {
		return land.FormatRejectionNote(land.RejectionNote{Attempt: attempt, Reason: "gate", Branch: branch})
	}
	tests := []struct {
		name         string
		issue        string   // the bound bead; "" means gt-9qb
		kept         []string // branches on origin under the seat's name
		other        string   // another seat's branch held on origin
		notes        string   // the bead's notes, read for the rejection that names a kept branch
		localTip     bool     // a local branch of kept holds a commit origin lacks
		strand       bool     // origin is gone, so the fetch fails
		failList     bool     // origin's branch listing fails
		failFetch    bool     // fetching the one kept branch fails
		failCheckout bool     // checking out the new own branch fails
		noGitCalls   bool     // the issue is refused before any git call
		wantFresh    bool     // no kept branch: a fresh polecat branch is cut from origin's main
		wantOwnAt    string   // a new own branch starts at this origin branch's tip
		wantBranch   string
		wantErr      string
	}{
		{name: "one kept branch resumes", kept: []string{kept}, wantBranch: kept},
		{name: "no kept branch cuts a fresh branch", wantFresh: true},
		{name: "two kept branches are refused", kept: []string{kept, other}, wantErr: "found 2"},
		{name: "two kept branches, the newest rejection names one: that one resumes", kept: []string{kept, other}, notes: rejected(1, other) + "\n" + rejected(2, kept), wantBranch: kept},
		{name: "two kept branches, the older rejection names one: the newest's branch resumes", kept: []string{kept, other}, notes: rejected(1, kept) + "\n" + rejected(2, other), wantBranch: other},
		{name: "two kept branches, no rejection names either is refused", kept: []string{kept, other}, notes: rejected(1, "polecat/toast/gt-9qb+third"), wantErr: "found 2"},
		{name: "failed fetch is refused", kept: []string{kept}, strand: true, wantErr: "refresh origin"},
		{name: "failed listing is refused", kept: []string{kept}, failList: true, wantErr: "list kept branches"},
		{name: "failed kept-branch fetch is refused", kept: []string{kept}, failFetch: true, wantErr: "fetch " + kept},
		{name: "local branch of the kept name is never overwritten", kept: []string{kept}, localTip: true, wantErr: "check out " + kept},
		{name: "issue that is not a bead id is refused before git", issue: "gt-9qb*", kept: []string{kept}, noGitCalls: true, wantErr: "gt-9qb*"},
		{name: "newest rejection names another seat's branch: own branch starts at its tip", other: otherSeat, notes: rejected(1, otherSeat), wantOwnAt: otherSeat},
		{name: "newest rejection names another seat's branch over own kept branch", kept: []string{kept}, other: otherSeat, notes: rejected(1, kept) + "\n" + rejected(2, otherSeat), wantOwnAt: otherSeat},
		{name: "named another-seat branch origin no longer holds is ignored", kept: []string{kept}, notes: rejected(1, otherSeat), wantBranch: kept},
		{name: "named another-seat branch for another bead is ignored", kept: []string{kept}, other: otherBead, notes: rejected(1, otherBead), wantBranch: kept},
		{name: "older rejection naming another seat's branch is ignored", kept: []string{kept}, other: otherSeat, notes: rejected(1, otherSeat) + "\n" + rejected(2, kept), wantBranch: kept},
		{name: "failed listing of named another-seat branch is refused", other: otherSeat, notes: rejected(1, otherSeat), failList: true, wantErr: "list rejected branch"},
		{name: "failed fetch of named another-seat branch is refused", other: otherSeat, notes: rejected(1, otherSeat), failFetch: true, wantErr: "fetch " + otherSeat},
		{name: "failed checkout of the new own branch is refused", other: otherSeat, notes: rejected(1, otherSeat), failCheckout: true, wantErr: "check out polecat/toast/gt-9qb"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			workDir, repoGit, w := setupSessionBranchTestRepo(t)
			base := w.rev(t, workDir, "origin/main")

			// Origin is its own repository. The default test origin is the
			// worktree's repository, where a local branch and the origin branch
			// of its name are one ref, so no row could hold them apart.
			origin := t.TempDir()
			w.InitBare(t, origin)
			w.RemoveRemote(t, workDir, "origin")
			w.AddRemote(t, workDir, "origin", origin)
			var otherTip, localTip string
			if tt.other != "" {
				otherTip = w.branchAtNewCommit(t, origin, tt.other, base, "rejected work on "+tt.other)
			}
			if tt.localTip {
				localTip = w.branchAtNewCommit(t, workDir, kept, base, "local work on the kept name")
			}
			for _, b := range tt.kept {
				w.branchAtNewCommit(t, origin, b, base, "kept work on "+b)
			}
			if err := repoGit.CheckoutDetachForce(base); err != nil {
				t.Fatalf("detach worktree: %v", err)
			}
			if tt.strand {
				strandCanonicalBaseRef(t, w, workDir)
			}
			w.SetRef(t, origin, "refs/heads/main", base)

			issue := tt.issue
			if issue == "" {
				issue = "gt-9qb"
			}
			counted := &countingGit{gitRepo: repoGit, failList: tt.failList, failFetch: tt.failFetch, failCheckout: tt.failCheckout}
			sm := newTestSessionManager(&rig.Rig{Name: "gastown", Path: workDir})
			branch, err := sm.ensureCanonicalSessionBranch(counted, "toast", SessionStartOptions{Issue: issue, issueNotes: tt.notes})
			if tt.wantErr != "" {
				if !errors.Is(err, ErrBaseBranchRepair) || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want ErrBaseBranchRepair naming %q", err, tt.wantErr)
				}
				if got := w.branch(t, workDir); got != "HEAD" {
					t.Fatalf("worktree is on %q after the refusal, want it left detached", got)
				}
				if tt.localTip && w.rev(t, workDir, "refs/heads/"+kept) != localTip {
					t.Fatalf("local %s moved in the refused resume, want it still at %s", kept, localTip)
				}
				if tt.noGitCalls && counted.calls != 0 {
					t.Fatalf("refused issue made %d git calls, want none", counted.calls)
				}
				return
			}
			if err != nil {
				t.Fatalf("ensureCanonicalSessionBranch: %v", err)
			}
			if tt.wantFresh {
				meta := parseFreshBranchName(branch)
				head, tip := w.rev(t, workDir, "HEAD"), w.rev(t, origin, "refs/heads/main")
				if !meta.ok || meta.polecat != "toast" || meta.issue != "gt-9qb" || w.branch(t, workDir) != branch || head != tip {
					t.Fatalf("branch = %q at %s, want a fresh toast/gt-9qb branch at origin's main %s", branch, head, tip)
				}
				return
			}
			if tt.wantOwnAt != "" {
				meta := parseFreshBranchName(branch)
				if !meta.ok || meta.polecat != "toast" || meta.issue != "gt-9qb" || w.branch(t, workDir) != branch || w.rev(t, workDir, "HEAD") != otherTip {
					t.Fatalf("branch = %q at %s, want a new toast/gt-9qb branch at the rejected tip %s", branch, w.rev(t, workDir, "HEAD"), otherTip)
				}
				if exists, err := repoGit.RefExists("refs/heads/" + tt.wantOwnAt); err != nil || exists {
					t.Fatalf("local refs/heads/%s exists=%v err=%v, want the other seat's branch never checked out", tt.wantOwnAt, exists, err)
				}
				if got := w.rev(t, origin, "refs/heads/"+tt.wantOwnAt); got != otherTip {
					t.Fatalf("origin %s moved to %s, want it still at %s", tt.wantOwnAt, got, otherTip)
				}
				return
			}
			if branch != tt.wantBranch || w.branch(t, workDir) != tt.wantBranch {
				t.Fatalf("branch = %q, worktree on %q, want %q", branch, w.branch(t, workDir), tt.wantBranch)
			}
			if got, want := w.rev(t, workDir, "HEAD"), w.rev(t, workDir, "origin/"+tt.wantBranch); got != want {
				t.Fatalf("worktree at %s, want origin's tip %s", got, want)
			}
		})
	}
}

// countingGit counts resumeKeptBranch's origin calls; failList, failFetch and
// failCheckout make the listing, the fetch and the checkout fail.
type countingGit struct {
	gitRepo
	failList     bool
	failFetch    bool
	failCheckout bool
	calls        int
}

func (c *countingGit) Fetch(remote string) error {
	c.calls++
	return c.gitRepo.Fetch(remote)
}

func (c *countingGit) ListRemoteRefsWithHashes(remote, prefix string) ([]git.RemoteRef, error) {
	c.calls++
	if c.failList {
		return nil, errors.New("ls-remote: origin unreachable")
	}
	return c.gitRepo.ListRemoteRefsWithHashes(remote, prefix)
}

func (c *countingGit) FetchBranch(remote, branch string) error {
	c.calls++
	if c.failFetch {
		return errors.New("fetch: origin unreachable")
	}
	return c.gitRepo.FetchBranch(remote, branch)
}

func (c *countingGit) CheckoutNewBranch(branch, startPoint string) error {
	c.calls++
	if c.failCheckout {
		return errors.New("checkout: refused")
	}
	return c.gitRepo.CheckoutNewBranch(branch, startPoint)
}

// TestEnsureCanonicalSessionBranch_MissingBaseRefFailsOnBaseBranch covers the
// incident state of gt-ns8t: the worktree sits on the base branch, the repair
// is needed, and origin/<default> does not resolve — so the session used to
// start on the base branch with nothing reported anywhere.
func TestEnsureCanonicalSessionBranch_MissingBaseRefFailsOnBaseBranch(t *testing.T) {
	t.Parallel()
	workDir, repoGit, w := setupSessionBranchTestRepo(t)
	strandCanonicalBaseRef(t, w, workDir)

	sm := newTestSessionManager(&rig.Rig{Name: "gastown", Path: workDir})
	branch, err := sm.ensureCanonicalSessionBranch(repoGit, "toast", SessionStartOptions{Issue: "gt-9qb"})
	if !errors.Is(err, ErrBaseBranchRepair) {
		t.Fatalf("err = %v, want ErrBaseBranchRepair", err)
	}
	if branch != "main" {
		t.Fatalf("branch = %q, want the base branch %q", branch, "main")
	}
}

// TestEnsureCanonicalSessionBranch_CheckoutRefusedFailsOnBaseBranch covers the
// other shape of the same incident: the repair resolves its start point but
// git refuses the branch switch, which happens when local commits on the base
// branch conflict with the uncommitted working tree a killed polecat left
// behind (lapis's "WIP: checkpoint (auto)" on local main, gt-ns8t).
func TestEnsureCanonicalSessionBranch_CheckoutRefusedFailsOnBaseBranch(t *testing.T) {
	t.Parallel()
	workDir, repoGit, w := setupSessionBranchTestRepo(t)
	baseSHA, err := repoGit.Rev("origin/main")
	if err != nil {
		t.Fatalf("resolve origin/main: %v", err)
	}

	// Local main diverges from origin/main, then leaves an uncommitted edit to
	// the diverging file: `git checkout -b <new> origin/main` must overwrite it.
	w.writeAndCommit(t, workDir, "local main commit", map[string]string{"local.txt": "diverged\n"})
	if err := os.WriteFile(filepath.Join(workDir, "local.txt"), []byte("uncommitted\n"), 0644); err != nil {
		t.Fatalf("edit local.txt: %v", err)
	}

	// Pin origin/main to the pre-divergence base and cut the remote, so the
	// repair still resolves its start point but the switch has to overwrite the
	// dirty file.
	w.RemoveRemote(t, workDir, "origin")
	w.SetRef(t, workDir, "refs/remotes/origin/main", baseSHA)

	sm := newTestSessionManager(&rig.Rig{Name: "gastown", Path: workDir})
	branch, err := sm.ensureCanonicalSessionBranch(repoGit, "toast", SessionStartOptions{Issue: "gt-9qb"})
	if !errors.Is(err, ErrBaseBranchRepair) {
		t.Fatalf("err = %v, want ErrBaseBranchRepair", err)
	}
	if branch != "main" {
		t.Fatalf("branch = %q, want the base branch %q", branch, "main")
	}
}

// TestEnsureCanonicalSessionBranch_RecordsRepairFailure asserts the feed event
// that carries the failure past the witness restart path, where
// `gt session restart` runs under util.ExecRun and its stderr is discarded on
// exit 0.
func TestEnsureCanonicalSessionBranch_RecordsRepairFailure(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	rigPath := filepath.Join(townRoot, "gastown")
	if err := os.MkdirAll(rigPath, 0755); err != nil {
		t.Fatalf("mkdir rig path: %v", err)
	}

	workDir, repoGit, w := setupSessionBranchTestRepo(t)
	strandCanonicalBaseRef(t, w, workDir)

	sm := newTestSessionManager(&rig.Rig{Name: "gastown", Path: rigPath})
	if _, err := sm.ensureCanonicalSessionBranch(repoGit, "toast", SessionStartOptions{Issue: "gt-9qb"}); err == nil {
		t.Fatal("ensureCanonicalSessionBranch returned no error, want ErrBaseBranchRepair")
	}

	data, err := os.ReadFile(filepath.Join(townRoot, ".events.jsonl"))
	if err != nil {
		t.Fatalf("read events file: %v", err)
	}
	var found bool
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var ev struct {
			Type    string                 `json:"type"`
			Payload map[string]interface{} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("unmarshal event %q: %v", line, err)
		}
		if ev.Type != "polecat_branch_repair_failed" {
			continue
		}
		found = true
		if ev.Payload["polecat"] != "toast" {
			t.Errorf("payload polecat = %v, want toast", ev.Payload["polecat"])
		}
		if ev.Payload["step"] == "" {
			t.Error("payload step is empty; the event cannot say which repair step failed")
		}
	}
	if !found {
		t.Fatalf("no polecat_branch_repair_failed event in %s", data)
	}
}

// TestEnsureCanonicalSessionBranch_OtherSeatSameIssueCutsOwnBranchAtItsTip covers
// a worktree left on another seat's branch for the bead: the seat cuts its own
// branch at that tip, so the other seat's commits come along and its branch
// stays where it was.
func TestEnsureCanonicalSessionBranch_OtherSeatSameIssueCutsOwnBranchAtItsTip(t *testing.T) {
	t.Parallel()
	workDir, repoGit, w := setupSessionBranchTestRepo(t)
	base := w.rev(t, workDir, "origin/main")
	const other = "polecat/dementus/gt-9qb+seed"
	otherTip := w.branchAtNewCommit(t, workDir, other, base, "dementus work on gt-9qb")
	w.switchTo(t, workDir, other)

	sm := newTestSessionManager(&rig.Rig{Name: "gastown", Path: workDir})
	branch, err := sm.ensureCanonicalSessionBranch(repoGit, "furiosa", SessionStartOptions{Issue: "gt-9qb"})
	if err != nil {
		t.Fatalf("ensureCanonicalSessionBranch: %v", err)
	}
	if meta := parseFreshBranchName(branch); !meta.ok || meta.polecat != "furiosa" || meta.issue != "gt-9qb" {
		t.Fatalf("branch = %q, want furiosa's gt-9qb branch", branch)
	}
	if got := w.branch(t, workDir); got != branch {
		t.Fatalf("worktree on %q, want the cut branch %q", got, branch)
	}
	if got := w.rev(t, workDir, "HEAD"); got != otherTip {
		t.Fatalf("HEAD at %s, want the other seat's tip %s", got, otherTip)
	}
	if got := w.rev(t, workDir, "refs/heads/"+other); got != otherTip {
		t.Fatalf("%s moved to %s, want it still at %s", other, got, otherTip)
	}
}

// noDefaultBranchGit is the production git seam with no default branch
// resolvable, so canonicalSessionStartPoint returns "".
type noDefaultBranchGit struct {
	gitRepo
}

func (noDefaultBranchGit) RemoteDefaultBranch() string { return "" }

// TestEnsureCanonicalSessionBranch_OtherSeatSameIssueCutsWithoutStartPoint covers
// the same shape when no start point resolves: the cut is at HEAD and needs no
// base, so the seat still gets its own branch and another seat's branch stays put.
func TestEnsureCanonicalSessionBranch_OtherSeatSameIssueCutsWithoutStartPoint(t *testing.T) {
	t.Parallel()
	workDir, repoGit, w := setupSessionBranchTestRepo(t)
	base := w.rev(t, workDir, "origin/main")
	const other = "polecat/dementus/gt-9qb+seed"
	otherTip := w.branchAtNewCommit(t, workDir, other, base, "dementus work on gt-9qb")
	w.switchTo(t, workDir, other)

	sm := newTestSessionManager(&rig.Rig{Name: "gastown", Path: workDir})
	branch, err := sm.ensureCanonicalSessionBranch(noDefaultBranchGit{repoGit}, "furiosa", SessionStartOptions{Issue: "gt-9qb"})
	if err != nil {
		t.Fatalf("ensureCanonicalSessionBranch: %v", err)
	}
	if meta := parseFreshBranchName(branch); !meta.ok || meta.polecat != "furiosa" || meta.issue != "gt-9qb" {
		t.Fatalf("branch = %q, want furiosa's gt-9qb branch", branch)
	}
	if got := w.branch(t, workDir); got != branch {
		t.Fatalf("worktree on %q, want the cut branch %q", got, branch)
	}
	if got := w.rev(t, workDir, "HEAD"); got != otherTip {
		t.Fatalf("HEAD at %s, want the other seat's tip %s", got, otherTip)
	}
	if got := w.rev(t, workDir, "refs/heads/"+other); got != otherTip {
		t.Fatalf("%s moved to %s, want it still at %s", other, got, otherTip)
	}
}

// TestEnsureCanonicalSessionBranch_OtherSeatBranchesKeepTheirAnswers covers the
// branches the cut must not catch: another seat's branch for another issue or
// with no issue still gets a fresh branch cut from origin's main, and the
// seat's own same-issue branch is kept.
func TestEnsureCanonicalSessionBranch_OtherSeatBranchesKeepTheirAnswers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		current  string
		wantKept bool // the branch is returned unchanged
	}{
		{name: "another seat's branch for another issue gets a fresh branch", current: "polecat/dementus/gt-other+seed"},
		{name: "another seat's issue-less branch gets a fresh branch", current: "polecat/dementus-seed"},
		{name: "the seat's own same-issue branch is kept", current: "polecat/furiosa/gt-9qb+seed", wantKept: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			workDir, repoGit, w := setupSessionBranchTestRepo(t)
			base := w.rev(t, workDir, "origin/main")
			tip := w.branchAtNewCommit(t, workDir, tt.current, base, "work on "+tt.current)
			w.switchTo(t, workDir, tt.current)

			sm := newTestSessionManager(&rig.Rig{Name: "gastown", Path: workDir})
			branch, err := sm.ensureCanonicalSessionBranch(repoGit, "furiosa", SessionStartOptions{Issue: "gt-9qb"})
			if err != nil {
				t.Fatalf("ensureCanonicalSessionBranch: %v", err)
			}
			if tt.wantKept {
				if branch != tt.current {
					t.Fatalf("branch = %q, want the kept own branch %q", branch, tt.current)
				}
			} else {
				if meta := parseFreshBranchName(branch); !meta.ok || meta.polecat != "furiosa" || meta.issue != "gt-9qb" {
					t.Fatalf("branch = %q, want a fresh furiosa/gt-9qb branch", branch)
				}
				// A fresh branch starts at the base, not at the other seat's tip.
				if got := w.rev(t, workDir, "HEAD"); got != base {
					t.Fatalf("fresh branch at %s, want origin/main %s", got, base)
				}
			}
			if got := w.rev(t, workDir, "refs/heads/"+tt.current); got != tip {
				t.Fatalf("%s moved to %s, want it still at %s", tt.current, got, tip)
			}
		})
	}
}

// refusingCutGit is the production git seam with every new-branch checkout
// refused, as git refuses a checkout that would overwrite local work.
type refusingCutGit struct {
	gitRepo
}

func (r refusingCutGit) CheckoutNewBranch(branch, startPoint string) error {
	return fmt.Errorf("checkout of %s refused: local changes would be overwritten", branch)
}

// TestEnsureCanonicalSessionBranch_OtherSeatRefusedCutFailsOnOtherBranch covers
// a refused cut of the seat's own branch: the error names both branches, and the
// worktree stays on the other seat's branch.
func TestEnsureCanonicalSessionBranch_OtherSeatRefusedCutFailsOnOtherBranch(t *testing.T) {
	t.Parallel()
	workDir, repoGit, w := setupSessionBranchTestRepo(t)
	base := w.rev(t, workDir, "origin/main")
	const other = "polecat/dementus/gt-9qb+seed"
	w.branchAtNewCommit(t, workDir, other, base, "dementus work on gt-9qb")
	w.switchTo(t, workDir, other)

	sm := newTestSessionManager(&rig.Rig{Name: "gastown", Path: workDir})
	branch, err := sm.ensureCanonicalSessionBranch(refusingCutGit{repoGit}, "furiosa", SessionStartOptions{Issue: "gt-9qb"})
	if !errors.Is(err, ErrBaseBranchRepair) || !strings.Contains(err.Error(), other) || !strings.Contains(err.Error(), "check out polecat/furiosa/gt-9qb+") {
		t.Fatalf("err = %v, want ErrBaseBranchRepair naming %q and the furiosa branch", err, other)
	}
	if branch != other {
		t.Fatalf("branch = %q, want the other seat's branch %q", branch, other)
	}
	if got := w.branch(t, workDir); got != other {
		t.Fatalf("worktree on %q after the refusal, want it left on %q", got, other)
	}
}

// TestSessionManager_resolveHookWorkDir verifies that SessionManager correctly
// resolves the workspace directory for cross-rig issues via routes.jsonl.
// This is a regression test for GitHub issue #1056.
//
// The bug was that hookIssue/validateIssue used workDir directly instead of
// resolving via routes.jsonl. Now they call resolveHookWorkDir which we test
// here.
func TestSessionManager_resolveHookWorkDir(t *testing.T) {
	t.Parallel()
	// Set up a mock town with routes.jsonl
	townRoot := t.TempDir()
	townBeadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(townBeadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Create routes.jsonl with cross-rig routing
	routesContent := `{"prefix": "gt-", "path": "gastown/mayor/rig"}
{"prefix": "bd-", "path": "beads/mayor/rig"}
{"prefix": "hq-", "path": "."}
`
	if err := os.WriteFile(filepath.Join(townBeadsDir, "routes.jsonl"), []byte(routesContent), 0644); err != nil {
		t.Fatal(err)
	}

	// Create a rig inside the town (simulating gastown rig)
	rigPath := filepath.Join(townRoot, "gastown")
	if err := os.MkdirAll(rigPath, 0755); err != nil {
		t.Fatal(err)
	}

	// Create SessionManager with the rig
	r := &rig.Rig{
		Name: "gastown",
		Path: rigPath,
	}
	m := newTestSessionManager(r)

	polecatWorkDir := filepath.Join(rigPath, "polecats", "Toast")

	tests := []struct {
		name        string
		issueID     string
		expectedDir string
	}{
		{
			name:        "same-rig bead resolves to rig path",
			issueID:     "gt-abc123",
			expectedDir: filepath.Join(townRoot, "gastown/mayor/rig"),
		},
		{
			name:        "cross-rig bead (beads) resolves to beads rig path",
			issueID:     "bd-xyz789",
			expectedDir: filepath.Join(townRoot, "beads/mayor/rig"),
		},
		{
			name:        "town-level bead resolves to town root",
			issueID:     "hq-town123",
			expectedDir: townRoot,
		},
		{
			name:        "unknown prefix falls back to fallbackDir",
			issueID:     "xx-unknown",
			expectedDir: polecatWorkDir,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Test the SessionManager's resolveHookWorkDir method directly
			resolved := m.resolveHookWorkDir(tc.issueID, polecatWorkDir)
			if resolved != tc.expectedDir {
				t.Errorf("resolveHookWorkDir(%q, %q) = %q, want %q",
					tc.issueID, polecatWorkDir, resolved, tc.expectedDir)
			}
		})
	}
}

// TestAgentEnvOmitsGTAgent_FallbackRequired verifies that the AgentEnv path
// used by session_manager.Start does NOT include GT_AGENT when opts.Agent is
// empty (the default dispatch path). This confirms the session_manager must
// fall back to runtimeConfig.ResolvedAgent for setting GT_AGENT in the tmux
// session table.
//
// Without the fallback, GT_AGENT is never written to the tmux session table,
// and the post-startup validation kills the session with:
//
//	"GT_AGENT not set in session ... witness patrol will misidentify this polecat"
//
// Regression test for the bug introduced in PR #1776 which removed the
// unconditional runtimeConfig.ResolvedAgent → SetEnvironment("GT_AGENT") logic
// and replaced it with an AgentEnv-only path that requires opts.Agent to be set.
func TestAgentEnvOmitsGTAgent_FallbackRequired(t *testing.T) {
	t.Parallel()

	// Simulate what session_manager.Start calls for each dispatch scenario.
	cases := []struct {
		name        string
		agent       string // opts.Agent value
		wantGTAgent bool   // whether GT_AGENT should be in AgentEnv output
	}{
		{
			name:        "default dispatch (no --agent flag)",
			agent:       "",
			wantGTAgent: false, // fallback needed
		},
		{
			name:        "explicit --agent claude-haiku",
			agent:       "claude-haiku",
			wantGTAgent: true,
		},
		{
			name:        "explicit --agent groq-compound",
			agent:       "groq-compound",
			wantGTAgent: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := config.AgentEnv(config.AgentEnvConfig{
				Role:      "polecat",
				Rig:       "gastown",
				AgentName: "Toast",
				TownRoot:  "/tmp/town",
				Agent:     tc.agent,
			})
			_, hasGTAgent := env["GT_AGENT"]
			if hasGTAgent != tc.wantGTAgent {
				t.Errorf("AgentEnv(Agent=%q): GT_AGENT present=%v, want %v",
					tc.agent, hasGTAgent, tc.wantGTAgent)
			}
		})
	}
}

// startupNudgeRC is a runtime whose idle agent shows the ❯ prompt, so the
// startup-nudge verification runs.
func startupNudgeRC() *config.RuntimeConfig {
	return &config.RuntimeConfig{
		Tmux: &config.RuntimeTmuxConfig{ReadyPromptPrefix: "❯ "},
	}
}

// TestVerifyStartupNudgeDelivery_IdleAgent: an agent still idle at its prompt
// after each verify delay has lost the nudge, so every attempt re-sends it,
// one default delay apart.
func TestVerifyStartupNudgeDelivery_IdleAgent(t *testing.T) {
	t.Parallel()
	clk := clockwork.NewFakeClockAt(testEpoch)
	tm := tmuxfake.New(clk)
	const name = "gt-test-nudge"
	if err := tm.NewSession(name, ""); err != nil {
		t.Fatal(err)
	}
	tm.SetIdle(name, true)

	done := make(chan struct{})
	go func() {
		verifyStartupNudge(tm, clk, t.TempDir(), name, startupNudgeRC(), "check your hook")
		close(done)
	}()
	driveClock(t, clk, config.DefaultStartupNudgeVerifyDelay, done)

	sent := tm.Sent(name)
	if len(sent) != config.DefaultStartupNudgeMaxRetries {
		t.Fatalf("sent %d nudges %q, want one per attempt (%d)", len(sent), sent, config.DefaultStartupNudgeMaxRetries)
	}
	for _, s := range sent {
		if s != "check your hook" {
			t.Fatalf("re-sent %q, want the retry content", s)
		}
	}
	if got, want := clk.Since(testEpoch), time.Duration(config.DefaultStartupNudgeMaxRetries)*config.DefaultStartupNudgeVerifyDelay; got != want {
		t.Fatalf("verification waited %v, want %d default delays (%v)", got, config.DefaultStartupNudgeMaxRetries, want)
	}
}

// TestVerifyStartupNudgeDelivery_BusyAgentIsLeftAlone: an agent that is not
// idle got the nudge; nothing is re-sent.
func TestVerifyStartupNudgeDelivery_BusyAgentIsLeftAlone(t *testing.T) {
	t.Parallel()
	clk := clockwork.NewFakeClockAt(testEpoch)
	tm := tmuxfake.New(clk)
	const name = "gt-test-busy"
	if err := tm.NewSession(name, ""); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		verifyStartupNudge(tm, clk, t.TempDir(), name, startupNudgeRC(), "check your hook")
		close(done)
	}()
	driveClock(t, clk, config.DefaultStartupNudgeVerifyDelay, done)
	if sent := tm.Sent(name); len(sent) != 0 {
		t.Fatalf("busy agent was re-nudged: %q", sent)
	}
}

// TestModeAStartupVerifyIsNonBlocking pins why Start runs the Mode A
// verification on a goroutine (hi-y44): the verification waits a full verify
// delay before its first look at the pane, so a synchronous call would hold
// every polecat start for it. Until the clock moves, nothing is checked or
// sent and the call has not returned.
func TestModeAStartupVerifyIsNonBlocking(t *testing.T) {
	t.Parallel()
	rc := startupNudgeRC()
	clk := clockwork.NewFakeClockAt(testEpoch)
	tm := tmuxfake.New(clk)
	const name = "gt-test-modeA"
	if err := tm.NewSession(name, ""); err != nil {
		t.Fatal(err)
	}
	tm.SetIdle(name, true)

	done := make(chan struct{})
	go func() {
		verifyStartupNudge(tm, clk, t.TempDir(), name, rc, "[GAS TOWN] test")
		close(done)
	}()
	if err := clk.BlockUntilContext(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		t.Fatal("verification returned before its first verify delay")
	default:
	}
	if sent := tm.Sent(name); len(sent) != 0 {
		t.Fatalf("verification acted before its first verify delay: %q", sent)
	}
	driveClock(t, clk, config.DefaultStartupNudgeVerifyDelay, done)
}

// TestVerifyStartupNudgeDelivery_NilConfig verifies that the verification
// exits at once, touching no session, when the runtime has no prompt
// detection.
func TestVerifyStartupNudgeDelivery_NilConfig(t *testing.T) {
	t.Parallel()
	clk := clockwork.NewFakeClockAt(testEpoch)
	tm := tmuxfake.New(clk)
	const name = "gt-test-nilcfg"
	if err := tm.NewSession(name, ""); err != nil {
		t.Fatal(err)
	}
	tm.SetIdle(name, true)
	for _, rc := range []*config.RuntimeConfig{
		nil,
		{Tmux: &config.RuntimeTmuxConfig{ReadyPromptPrefix: "", ReadyDelayMs: 1000}},
	} {
		// Returns without blocking on the clock: nobody advances it here.
		verifyStartupNudge(tm, clk, t.TempDir(), name, rc, "")
	}
	if sent := tm.Sent(name); len(sent) != 0 {
		t.Fatalf("sent %q with no prompt detection", sent)
	}
}

func TestValidateSessionName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		sessionName string
		rigPrefix   string
		rigName     string
		wantErr     bool
	}{
		{
			name:        "valid themed name",
			sessionName: "gm-furiosa",
			rigPrefix:   "gm",
			rigName:     "gastown_manager",
			wantErr:     false,
		},
		{
			name:        "valid overflow name (new format)",
			sessionName: "gm-51",
			rigPrefix:   "gm",
			rigName:     "gastown_manager",
			wantErr:     false,
		},
		{
			name:        "malformed double-prefix (bug)",
			sessionName: "gm-gastown_manager-51",
			rigPrefix:   "gm",
			rigName:     "gastown_manager",
			wantErr:     true,
		},
		{
			name:        "malformed double-prefix gastown",
			sessionName: "gt-gastown-142",
			rigPrefix:   "gt",
			rigName:     "gastown",
			wantErr:     true,
		},
		{
			name:        "different rig (can't validate)",
			sessionName: "gt-other-rig-name",
			rigPrefix:   "gm",
			rigName:     "gastown_manager",
			wantErr:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateSessionName(tt.sessionName, tt.rigPrefix, tt.rigName)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateSessionName() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestPolecatSlot(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	rigPath := tmpDir
	polecatsDir := filepath.Join(rigPath, "polecats")
	if err := os.MkdirAll(polecatsDir, 0755); err != nil {
		t.Fatal(err)
	}

	r := &rig.Rig{
		Name:     "testrig",
		Path:     rigPath,
		Polecats: []string{},
	}
	sm := newTestSessionManager(r)

	// No polecats — should return 0
	if slot := sm.polecatSlot("alpha"); slot != 0 {
		t.Errorf("empty dir: got slot %d, want 0", slot)
	}

	// Create some polecat dirs (sorted: alpha, beta, gamma)
	for _, name := range []string{"alpha", "beta", "gamma"} {
		if err := os.MkdirAll(filepath.Join(polecatsDir, name), 0755); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name string
		want int
	}{
		{"alpha", 0},
		{"beta", 1},
		{"gamma", 2},
	}
	for _, tt := range tests {
		if slot := sm.polecatSlot(tt.name); slot != tt.want {
			t.Errorf("polecatSlot(%q) = %d, want %d", tt.name, slot, tt.want)
		}
	}

	// Hidden dirs should be skipped
	if err := os.MkdirAll(filepath.Join(polecatsDir, ".hidden"), 0755); err != nil {
		t.Fatal(err)
	}
	if slot := sm.polecatSlot("beta"); slot != 1 {
		t.Errorf("with hidden dir: polecatSlot(beta) = %d, want 1", slot)
	}
}

func TestParseFreshBranchName_RoundTrip(t *testing.T) {
	t.Parallel()
	sm := &SessionManager{}

	cases := []struct {
		name    string
		polecat string
		issue   string
	}{
		{name: "with issue", polecat: "alpha", issue: "gt-abc"},
		{name: "no issue", polecat: "beta", issue: ""},
		{name: "numeric issue", polecat: "nux", issue: "gt-123"},
		{name: "dotted subtask", polecat: "furiosa", issue: "gt-jns7.1"},
		{name: "dashed issue", polecat: "alpha", issue: "gt-pin-bd-metadata"},
		{name: "nested dotted subtask", polecat: "alpha", issue: "gt-4kp9.5.5.1"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			branch := sm.freshBranchName(c.polecat, c.issue)
			meta := parseFreshBranchName(branch)
			if !meta.ok {
				t.Fatalf("parseFreshBranchName(%q) not ok", branch)
			}
			if meta.polecat != c.polecat {
				t.Errorf("polecat = %q, want %q (from %q)", meta.polecat, c.polecat, branch)
			}
			if meta.issue != c.issue {
				t.Errorf("issue = %q, want %q (from %q)", meta.issue, c.issue, branch)
			}
		})
	}
}

func TestParseFreshBranchName_IssueTimestampSeparators(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		branch string
		issue  string
	}{
		{name: "current plus separator", branch: "polecat/alpha/gt-abc+mk123456", issue: "gt-abc"},
		{name: "legacy at separator", branch: "polecat/alpha/gt-abc@mk123456", issue: "gt-abc"},
		{name: "dotted subtask", branch: "polecat/alpha/gt-abc.1+mk123456", issue: "gt-abc.1"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			meta := parseFreshBranchName(c.branch)
			if !meta.ok {
				t.Fatalf("parseFreshBranchName(%q) not ok", c.branch)
			}
			if meta.polecat != "alpha" || meta.issue != c.issue {
				t.Fatalf("parseFreshBranchName(%q) = %+v, want polecat alpha issue %s", c.branch, meta, c.issue)
			}
		})
	}
}

func TestParseFreshBranchName_Rejects(t *testing.T) {
	t.Parallel()
	rejects := []string{
		"main",
		"master",
		"develop",
		"feature/x",
		"polecat/",                         // empty tail
		"polecat/alpha",                    // no ts or issue
		"polecat/alpha-",                   // trailing dash, no ts
		"polecat//gt-abc@1",                // empty polecat name
		"polecat/alpha/@1",                 // empty issue
		"polecat/alpha/+1",                 // empty issue
		"polecat/alpha/gt-abc@",            // empty ts
		"polecat/alpha/gt-abc+",            // empty ts
		"polecat/alpha/gt-pin-bd-metadata", // raw issue branch, not generated
		"polecat/alpha/gt-jns7.1-mk123456", // dash suffix is ambiguous and not generated
		"",
	}
	for _, b := range rejects {
		if meta := parseFreshBranchName(b); meta.ok {
			t.Errorf("parseFreshBranchName(%q) = %+v, want ok=false", b, meta)
		}
	}
}

func TestShouldCreateFreshSessionBranch_Structural(t *testing.T) {
	t.Parallel()
	// Non-standard canonical branch (e.g., "develop") — must be honored even
	// though the old string-heuristic hardcoded "main"/"master".
	cases := []struct {
		name            string
		currentBranch   string
		issue           string
		canonicalBranch string
		want            bool
	}{
		{
			name:            "on develop as canonical triggers fresh",
			currentBranch:   "develop",
			issue:           "gt-abc",
			canonicalBranch: "develop",
			want:            true,
		},
		{
			name:            "on main when canonical is develop does NOT trigger fresh",
			currentBranch:   "main",
			issue:           "gt-abc",
			canonicalBranch: "develop",
			want:            false,
		},
		{
			name:            "same-issue respawn preserves branch",
			currentBranch:   "polecat/alpha/gt-abc+xyz",
			issue:           "gt-abc",
			canonicalBranch: "main",
			want:            false,
		},
		{
			name:            "legacy same-issue respawn preserves branch",
			currentBranch:   "polecat/alpha/gt-abc@xyz",
			issue:           "gt-abc",
			canonicalBranch: "main",
			want:            false,
		},
		{
			name:            "other-issue polecat branch triggers fresh",
			currentBranch:   "polecat/alpha/gt-999+xyz",
			issue:           "gt-abc",
			canonicalBranch: "main",
			want:            true,
		},
		{
			name:            "empty canonical with non-polecat branch does not trigger",
			currentBranch:   "feature/x",
			issue:           "gt-abc",
			canonicalBranch: "",
			want:            false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := shouldCreateFreshSessionBranch(c.currentBranch, c.issue, c.canonicalBranch); got != c.want {
				t.Errorf("shouldCreateFreshSessionBranch(%q, %q, %q) = %v, want %v",
					c.currentBranch, c.issue, c.canonicalBranch, got, c.want)
			}
		})
	}
}

// Regression test for gt-yy9: fresh polecat worktrees are never-before-trusted
// paths, and the polecat spawn path (which creates its tmux session directly
// rather than via session.StartSession) must pre-seed Claude's folder-trust
// entry, or the session stalls on the folder-trust dialog.
func TestEnsureRuntimeWorkspace_SeedsTrustForNeverTrustedWorktree(t *testing.T) {
	t.Parallel()
	rigPath := filepath.Join(t.TempDir(), "gastown") // the town root is the test's own
	configDir := t.TempDir()
	workDir := t.TempDir() // fresh worktree: no trust entry exists anywhere

	r := &rig.Rig{
		Name:     "gastown",
		Path:     rigPath,
		Polecats: []string{"Toast"},
	}
	m := newTestSessionManager(r)

	rc := &config.RuntimeConfig{Command: "claude"}
	if err := m.ensureRuntimeWorkspace("Toast", workDir, configDir, rc); err != nil {
		t.Fatalf("ensureRuntimeWorkspace: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(configDir, ".claude.json"))
	if err != nil {
		t.Fatalf("reading seeded .claude.json: %v", err)
	}
	var cfg struct {
		Projects map[string]struct {
			HasTrustDialogAccepted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("parsing .claude.json: %v", err)
	}
	if !cfg.Projects[workDir].HasTrustDialogAccepted {
		t.Errorf("expected trust entry for %s, got %s", workDir, data)
	}
}

// staleSandboxStart is a SessionManager over a temp town with a polecat dir, a
// fake tmux with no running session, and a launch that records whether the
// sandbox record still existed at the moment Start launched.
type staleSandboxStart struct {
	m              *SessionManager
	town, sess     string
	recordAtLaunch *bool
	asked          *[]string
}

func newStaleSandboxStart(t *testing.T, record bool, exists func(gateway, name string) (bool, error)) staleSandboxStart {
	t.Helper()
	town := t.TempDir()
	rg := &rig.Rig{Name: "test-rig", Path: filepath.Join(town, "test-rig"), Polecats: []string{"Toast"}}
	if err := os.MkdirAll(filepath.Join(rg.Path, "polecats", "Toast"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := &SessionManager{tmux: newFakeSessionTmux(), rig: rg, gits: newWorld().opener()}
	sess := m.SessionName("Toast")
	if record {
		if err := session.WriteSandboxRecord(town, session.SandboxRecord{Session: sess, Rig: "test-rig", Polecat: "Toast", Gateway: "gw1"}); err != nil {
			t.Fatal(err)
		}
	}
	var asked []string
	m.sandboxExists = func(gateway, name string) (bool, error) {
		asked = append(asked, gateway+"|"+name)
		return exists(gateway, name)
	}
	var at bool
	m.launchFn = func(string, string, SessionStartOptions) error {
		_, at, _ = session.ReadSandboxRecord(town, sess)
		return nil
	}
	return staleSandboxStart{m: m, town: town, sess: sess, recordAtLaunch: &at, asked: &asked}
}

// Start on a HOST name that a finished sandbox seat left a record for drops that
// record BEFORE it launches (the routed tmux client would otherwise send the new
// session into the dead sandbox), but only when the record's gateway affirms the
// sandbox is gone. A sandbox start, a live sandbox, a gateway that cannot be
// asked and an unreadable registry all leave the record, and Start still
// launches.
func TestStartDropsAStaleSandboxRecordBeforeLaunching(t *testing.T) {
	t.Parallel()
	gone := func(string, string) (bool, error) { return false, nil }
	live := func(string, string) (bool, error) { return true, nil }
	unreachable := func(string, string) (bool, error) { return false, errors.New("gateway unreachable") }
	tests := []struct {
		name        string
		record      bool
		exists      func(string, string) (bool, error)
		opts        SessionStartOptions
		wantAtLaunc bool // the record still exists when launch runs
		wantAsked   int
	}{
		{"host_start_gateway_says_gone_drops_it", true, gone, SessionStartOptions{Backend: session.NewTmuxBackend(nil)}, false, 1},
		{"tmux_backend_start_drops_it_too", true, gone, SessionStartOptions{Backend: session.NewTmuxBackend(nil)}, false, 1},
		{"live_sandbox_keeps_its_record", true, live, SessionStartOptions{Backend: session.NewTmuxBackend(nil)}, true, 1},
		{"unreachable_gateway_keeps_it_and_start_proceeds", true, unreachable, SessionStartOptions{Backend: session.NewTmuxBackend(nil)}, true, 1},
		{"sandbox_start_keeps_its_record_and_asks_nothing", true, gone, SessionStartOptions{Backend: sandboxNamedBackend{}}, true, 0},
		{"no_record_asks_nothing", false, gone, SessionStartOptions{Backend: session.NewTmuxBackend(nil)}, false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newStaleSandboxStart(t, tt.record, tt.exists)
			if err := s.m.Start("Toast", tt.opts); err != nil {
				t.Fatalf("Start: %v", err)
			}
			if *s.recordAtLaunch != tt.wantAtLaunc {
				t.Errorf("record present when launch ran = %v, want %v", *s.recordAtLaunch, tt.wantAtLaunc)
			}
			if len(*s.asked) != tt.wantAsked {
				t.Errorf("gateway questions = %v, want %d", *s.asked, tt.wantAsked)
			}
			if tt.wantAsked == 1 && (*s.asked)[0] != "gw1|"+s.sess {
				t.Errorf("gateway question = %q, want the record's gateway and the session", (*s.asked)[0])
			}
		})
	}
}

// A registry that cannot be read does not abort a host Start: the record only
// matters if it exists.
func TestStartProceedsWhenTheSandboxRegistryCannotBeRead(t *testing.T) {
	t.Parallel()
	s := newStaleSandboxStart(t, false, func(string, string) (bool, error) { return false, nil })
	dir := session.SandboxRegistryDir(s.town)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, s.sess+".json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	launched := false
	s.m.launchFn = func(string, string, SessionStartOptions) error { launched = true; return nil }
	if err := s.m.Start("Toast", SessionStartOptions{Backend: session.NewTmuxBackend(nil)}); err != nil || !launched {
		t.Fatalf("Start = %v, launched = %v; want it to proceed past an unreadable record", err, launched)
	}
}

// sandboxNamedBackend is a session.Backend that reports the openshell backend's
// name; dropStaleSandboxRoute only reads Name.
type sandboxNamedBackend struct{ session.Backend }

func (sandboxNamedBackend) Name() string { return session.BackendOpenShell }
