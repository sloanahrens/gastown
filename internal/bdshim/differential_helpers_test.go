package bdshim

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/bdshim/golden"
	"github.com/steveyegge/gastown/tracker/api"
	"github.com/steveyegge/gastown/tracker/server"
	"github.com/steveyegge/gastown/tracker/store"
	"github.com/steveyegge/gastown/tracker/store/storetest"
)

// The fixture town the differential test runs in: one rig on the tracker,
// whose beads carry the prefix the recorder initialized the fixture database
// with. Every row routes to it, by its ids or by the working directory.
const routeFixture = `{"path":".","prefix":"fx-","backend":"tracker"}`

// fixtureActor is the actor the recorder pinned for bd's environment
// (cmd/bdshim-record/container.go), so a row's links and beads read with the
// same author bd recorded.
const fixtureActor = "bdshim-record"

// fixtureAuthorEmail is the author email the recorder pinned beside the actor,
// which bd stamps on a created bead as its owner (cmd/bdshim-record/container.go,
// pinnedIdentity).
const fixtureAuthorEmail = "bdshim-record@example.invalid"

// The recorder's outputs, read from the package the shim's test runs in.
const (
	goldenDirectory = "../../cmd/bdshim/testdata/golden"
	fixtureFile     = "../../cmd/bdshim/testdata/fixture.jsonl"
)

// differentialRows is the argv of every golden, keyed by the file stem the
// recorder writes (cmd/bdshim-record/table.go). The stem drops a row's
// operands, so a golden file alone cannot say what bd was asked; a golden the
// table does not name fails the run rather than being skipped.
var differentialRows = []differentialRow{
	// Read rows.
	{stem: "show-json", argv: []string{"show", "--json", "fx-1"}},
	{stem: "list-json", argv: []string{"list", "--json"}},
	{stem: "list-json-status-open", argv: []string{"list", "--json", "--status", "open"}},
	{stem: "list-json-all-limit-0", argv: []string{"list", "--json", "--all", "--limit", "0"}},
	{stem: "list-json-parent-fx-parent", argv: []string{"list", "--json", "--parent", "fx-parent"}},
	{stem: "list-json-type-task", argv: []string{"list", "--json", "--type", "task"}},
	{stem: "list-json-label-gt-agent", argv: []string{"list", "--json", "--label", "gt:agent"}},
	{stem: "list-id-fx-1-include-infra-all-json-flat-no-pager", argv: []string{"list", "--id", "fx-1", "--include-infra", "--all", "--json", "--flat", "--no-pager"}},
	{stem: "ready-json", argv: []string{"ready", "--json"}},
	{stem: "ready-json-limit-5", argv: []string{"ready", "--json", "--limit", "5"}},
	{stem: "ready-json-unassigned", argv: []string{"ready", "--json", "--unassigned"}},
	{stem: "query-json", argv: []string{"query", "--json", "status=open"}},
	{stem: "query-json-all-limit-0", argv: []string{"query", "--json", "--all", "--limit", "0", "status=open"}},
	{stem: "search-json-limit-10-status-open", argv: []string{"search", "--json", "--limit", "10", "--status", "open", "fixture"}},
	{stem: "blocked-json", argv: []string{"blocked", "--json"}},
	{stem: "comments-json", argv: []string{"comments", "--json", "fx-1"}},
	{stem: "children-json", argv: []string{"children", "--json", "fx-parent"}},
	{stem: "count-status-open", argv: []string{"count", "--status", "open"}},
	{stem: "count-by-status", argv: []string{"count", "--by-status"}},
	{stem: "stats-json", argv: []string{"stats", "--json"}},
	{stem: "config-list", argv: []string{"config", "list"}},
	{stem: "config-get", argv: []string{"config", "get", "export.auto"}},
	{stem: "kv-list", argv: []string{"kv", "list"}},
	{stem: "kv-get", argv: []string{"kv", "get", "fixture-key"}},
	{stem: "dep-list-direction-down-json", argv: []string{"dep", "list", "--direction", "down", "--json", "fx-1"}},
	{stem: "label-list-json", argv: []string{"label", "list", "--json", "fx-1"}},
	{stem: "events-tail", argv: []string{"events", "tail", "0"}},

	// Mutating rows: each runs against a store seeded afresh, as the recorder
	// gave each of them a copy of the fixture.
	{stem: "create-title-fixture-created-type-task-priority-3-json", argv: []string{"create", "--title", "fixture-created", "--type", "task", "--priority", "3", "--json"}},
	{stem: "update-status-in-progress", argv: []string{"update", "--status", "in_progress", "fx-1"}},
	{stem: "close-reason-fixture-close", argv: []string{"close", "--reason", "fixture-close", "fx-1"}},
	{stem: "close-force-reason-fixture-close", argv: []string{"close", "--force", "--reason", "fixture-close", "fx-1"}},
	{stem: "reopen", argv: []string{"reopen", "fx-1"}},
	{stem: "delete-force", argv: []string{"delete", "--force", "fx-1"}},
	{stem: "defer-reason-fixture-defer", argv: []string{"defer", "--reason", "fixture-defer", "fx-1"}},
	{stem: "undefer", argv: []string{"undefer", "fx-1"}},
	{stem: "unclaim", argv: []string{"unclaim", "fx-1"}},
	{stem: "dep-add", argv: []string{"dep", "add", "fx-1", "fx-2"}},
	{stem: "label-add", argv: []string{"label", "add", "fx-1", "fixture-label"}},
	{stem: "kv-set", argv: []string{"kv", "set", "fixture-key", "fixture-value"}},
	{stem: "config-set", argv: []string{"config", "set", "export.auto", "false"}},
}

// knownUnhandledVerbs is the tracker verbs the shim has no handler for yet,
// keyed as the registry is: bd's verb. An entry goes when its handler lands
// (the test below fails on it until then). A golden row
// whose verb is here is skipped. The list only shrinks: a test fails on an
// entry whose verb has gained a handler, and on a golden row whose verb is
// neither handled nor listed. It is empty: every verb a golden row names now
// has a handler (gt-p85pw.99 answered the last three, config, events and
// stats).
var knownUnhandledVerbs = map[string]bool{}

// seatDivergence is the answer the shim gives where bd's differs by design.
type seatDivergence struct {
	stdout string
	exit   int
}

// knownSeatDivergences names the golden rows whose shim answer is NOT bd's, by
// design (gt-jbetd). close --force: bd closes past the blocker; the shim's close
// handler answers only --reason and refuses --force by name before it reaches
// the tracker, with nothing on stdout and exit 1, which is also what gt-gk7ga
// wants for a seat (only an admin token closes past the fences). The map only
// shrinks: an entry whose shim answer has become bd's fails the run.
var knownSeatDivergences = map[string]seatDivergence{
	"close-force-reason-fixture-close": {stdout: "", exit: 1},
}

// awaitingRecording names the divergence rows with no golden bdshim-record in
// the tree. The run asserts the shim's answer against the listed difference and
// skips the golden comparison, which it makes once the golden exists; an entry
// whose golden exists fails, so the list only shrinks.
var awaitingRecording = map[string]bool{}

// newDifferentialCase is the run the committed goldens get: the real golden
// directory, the fixture file the recorder seeded from, and the shim's own
// handler registry.
func newDifferentialCase(t *testing.T) differentialCase {
	t.Helper()
	fixture, keep := readFixture(t)
	town := newTown(t, routeFixture)
	// A handler that resolves the town rather than walking for the route table
	// finds this one, as it would in a town, instead of finding none.
	writeFile(t, filepath.Join(town, "mayor", "town.json"), `{"type":"town","version":2,"name":"differential-test"}`+"\n")
	return differentialCase{
		dir:      goldenDirectory,
		rows:     differentialRows,
		handlers: handlers,
		known:    knownUnhandledVerbs,
		diverge:  knownSeatDivergences,
		awaiting: awaitingRecording,
		keep:     keep,
		run: func(argv []string) ([]byte, []byte, int, error) {
			return runFixtureRowWithStderr(t, town, fixture, argv)
		},
	}
}

// fixtureBead is the part of a fixture line the tracker store is seeded from.
// The recorder's import carries the rest; a field neither this test nor the
// store's create takes is left out, and the golden normalizes the values a run
// decides (timestamps, minted ids) away.
type fixtureBead struct {
	ID           string           `json:"id"`
	Title        string           `json:"title"`
	Description  string           `json:"description"`
	Status       string           `json:"status"`
	IssueType    string           `json:"issue_type"`
	Priority     int              `json:"priority"`
	CloseReason  string           `json:"close_reason"`
	Labels       []string         `json:"labels"`
	Dependencies []fixtureDep     `json:"dependencies"`
	Comments     []fixtureComment `json:"comments"`
}

// fixtureDep is one dependency a fixture line holds.
type fixtureDep struct {
	IssueID     string `json:"issue_id"`
	DependsOnID string `json:"depends_on_id"`
	Type        string `json:"type"`
}

// fixtureComment is one comment a fixture line holds.
type fixtureComment struct {
	ID      string `json:"id"`
	IssueID string `json:"issue_id"`
	Author  string `json:"author"`
	Text    string `json:"text"`
}

// readFixture reads the fixture file the recorder seeded its database from, and
// returns every id it holds: an id the fixture names is one the goldens keep, so
// golden.Normalize leaves it alone.
func readFixture(t *testing.T) ([]fixtureBead, map[string]bool) {
	t.Helper()
	data, err := os.ReadFile(fixtureFile)
	if err != nil {
		t.Fatalf("reading the fixture %s: %v", fixtureFile, err)
	}
	var fixture []fixtureBead
	keep := make(map[string]bool)
	for line, text := range bytes.Split(data, []byte("\n")) {
		text = bytes.TrimSpace(text)
		if len(text) == 0 {
			continue
		}
		var bead fixtureBead
		if err := json.Unmarshal(text, &bead); err != nil {
			t.Fatalf("fixture line %d is not a bead: %v", line+1, err)
		}
		fixture = append(fixture, bead)
		var raw map[string]any
		if err := json.Unmarshal(text, &raw); err != nil {
			t.Fatalf("fixture line %d is not a bead: %v", line+1, err)
		}
		golden.CollectIDs(raw, keep)
	}
	if len(fixture) == 0 {
		t.Fatalf("the fixture %s holds no bead", fixtureFile)
	}
	return fixture, keep
}

// fixtureTime is when the recorder's fixture database holds every bead: one
// import, one timestamp. Seeding at a fixed time reproduces both the golden's
// times and bd's list order, which breaks equal-priority ties by id; a real
// clock would stamp each bead separately and order them by seed time instead.
var fixtureTime = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// seedFixture returns a tracker store holding the fixture's beads, with their
// dependencies, comments and closed state.
func seedFixture(t *testing.T, fixture []fixtureBead) *storetest.Fake {
	t.Helper()
	// The identity stays on the context for the dependency links and closes;
	// the recorder's import left every bead with no creator or owner, so the
	// create carries neither.
	ctx := api.WithIdentity(context.Background(), api.Identity{Actor: fixtureActor, Scope: api.ScopeAdmin})
	st := storetest.NewFakeWithClock(func() time.Time { return fixtureTime })
	for _, bead := range fixture {
		_, err := st.CreateIssue(ctx, api.CreateParams{
			ID: bead.ID, Title: bead.Title, Description: bead.Description,
			Type: bead.IssueType, Priority: bead.Priority, Labels: bead.Labels,
		})
		if err != nil {
			t.Fatalf("seeding bead %s: %v", bead.ID, err)
		}
	}
	for _, bead := range fixture {
		for _, dep := range bead.Dependencies {
			if err := st.AddDependency(ctx, dep.IssueID, dep.DependsOnID, dep.Type); err != nil {
				t.Fatalf("seeding dependency %s -> %s: %v", dep.IssueID, dep.DependsOnID, err)
			}
		}
		for _, comment := range bead.Comments {
			// The golden holds the comment id bd's import read from the
			// fixture, so the store is seeded with that id rather than one the
			// fake mints; a fixture comment with no id cannot be replayed.
			if comment.ID == "" {
				t.Fatalf("the fixture's comment on %s has no id", comment.IssueID)
			}
			if err := st.SeedComment(comment.ID, comment.IssueID, comment.Author, comment.Text); err != nil {
				t.Fatalf("seeding comment %s on %s: %v", comment.ID, comment.IssueID, err)
			}
		}
		if bead.Status == "closed" {
			if err := st.CloseIssues(ctx, []string{bead.ID}, bead.CloseReason, false); err != nil {
				t.Fatalf("seeding closed bead %s: %v", bead.ID, err)
			}
		}
	}
	return st
}

// TestSeedFixtureSeedsBeadsWithNoCreatorOrOwner: the recorder's imported
// database holds every fixture bead with no created_by and no owner, so the
// replay store's beads carry neither; a row that starts printing either field
// would otherwise differ from the golden on every seeded bead.
func TestSeedFixtureSeedsBeadsWithNoCreatorOrOwner(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	_, _, _, st := fixtureEnvWithStore(t, newTown(t, routeFixture), fixture, []string{"list"})
	ids := make([]string, 0, len(fixture))
	for _, bead := range fixture {
		ids = append(ids, bead.ID)
	}
	got, err := st.GetIssues(t.Context(), ids)
	if err != nil {
		t.Fatalf("reading the seeded beads: %v", err)
	}
	if len(got) != len(fixture) {
		t.Fatalf("the replay store holds %d of the fixture's %d beads", len(got), len(fixture))
	}
	for _, bead := range fixture {
		is, ok := got[bead.ID]
		if !ok {
			t.Errorf("the replay store holds no bead %s", bead.ID)
			continue
		}
		if is.CreatedBy != "" {
			t.Errorf("seeded bead %s has created_by %q, want empty", bead.ID, is.CreatedBy)
		}
		if is.Owner != "" {
			t.Errorf("seeded bead %s has owner %q, want empty", bead.ID, is.Owner)
		}
	}
}

// runFixtureRow answers one row the way a real bd command would reach the
// handlers: the shim's own entry point, with a town of the fixture's, a tracker
// server holding the fixture, and the environment a seat carries. The store is
// seeded afresh, so a mutating row cannot change another row's answer.
func runFixtureRow(t *testing.T, town string, fixture []fixtureBead, argv []string) ([]byte, int, error) {
	t.Helper()
	stdout, _, exit, err := runFixtureRowWithStderr(t, town, fixture, argv)
	return stdout, exit, err
}

// runFixtureRowWithStderr is runFixtureRow with what the shim wrote to stderr,
// for a caller that prints it beside a differing answer (gt-wt5pg).
func runFixtureRowWithStderr(t *testing.T, town string, fixture []fixtureBead, argv []string) (stdout, stderr []byte, exit int, err error) {
	t.Helper()
	env, stdoutBuf, stderrBuf := fixtureEnv(t, town, fixture, argv)
	// A row the router sends anywhere but the tracker rig cannot be compared
	// with a handler's answer, so it fails as a fixture the test cannot answer
	// rather than being diffed against bd.real.
	d, err := Decide(env.Getenv, env.Getwd, argv)
	if err != nil {
		return nil, stderrBuf.Bytes(), 0, fmt.Errorf("routing %v: %w", argv, err)
	}
	if !d.Tracker {
		return nil, stderrBuf.Bytes(), 0, fmt.Errorf("the fixture town routes %v to bd.real, not to its tracker rig", argv)
	}
	code := Main(env)
	return stdoutBuf.Bytes(), stderrBuf.Bytes(), code, nil
}

// fixtureEnv is the environment one row reaches the shim's handlers with: a
// town of the fixture's, a tracker server holding a fresh copy of the fixture,
// and the token a seat carries. It also hands back the streams the answer and
// the shim's own messages are captured on.
func fixtureEnv(t *testing.T, town string, fixture []fixtureBead, argv []string) (Env, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	env, stdout, stderr, _ := fixtureEnvWithStore(t, town, fixture, argv)
	return env, stdout, stderr
}

// fixtureEnvWithStore is fixtureEnv with the seeded store in hand, for a test
// that changes what the row will read.
func fixtureEnvWithStore(t *testing.T, town string, fixture []fixtureBead, argv []string) (Env, *bytes.Buffer, *bytes.Buffer, *storetest.Fake) {
	t.Helper()
	return fixtureEnvWithStoreOf(t, town, fixture, argv, func(s *fixtureStore) store.Store { return s })
}

// fixtureEnvWithStoreOf is fixtureEnvWithStore with the store the tracker server
// reads and writes chosen by wrap, which takes the fixture's store and returns
// the one served in its place: a test that records the writes the shim sends
// wraps it, and a test that changes nothing passes the store through.
func fixtureEnvWithStoreOf(t *testing.T, town string, fixture []fixtureBead, argv []string, wrap func(*fixtureStore) store.Store) (Env, *bytes.Buffer, *bytes.Buffer, *storetest.Fake) {
	t.Helper()
	ctx := context.Background()
	st := seedFixture(t, fixture)
	token, err := st.IssueTokenScoped(ctx, fixtureActor, api.ScopeAdmin, nil)
	if err != nil {
		t.Fatalf("issuing the fixture store's token: %v", err)
	}
	//testpolicy:allow no-network — a handler builds its tracker client from the environment (backend.FromEnv), so there is no HTTP seam to script: the row is only answered if the handler takes its own request path to this server, which is in-process over the in-memory store on loopback and never leaves the test
	ts := httptest.NewServer(server.New(server.Config{
		Store: wrap(&fixtureStore{Fake: st, config: map[string]string{}}), Auth: st, Health: fixtureHealth{}, SchemaLevel: api.SchemaLevel,
	}).Handler())
	t.Cleanup(func() {
		if err := closeFixtureServer(ts, fixtureDrainTimeout); err != nil {
			t.Errorf("draining the fixture's tracker server: %v", err)
		}
	})

	getenv := func(name string) string {
		switch name {
		case "TRACKER_URL":
			return ts.URL
		case "TRACKER_TOKEN":
			return token
		case "GIT_AUTHOR_EMAIL":
			// A seat is spawned with its git identity in the environment
			// (config.GitIdentityEnv), and bd stamps a new bead's owner from
			// it. The replay carries the identity the recorder pinned, so a
			// create row is compared with bd's answer to the same environment.
			return fixtureAuthorEmail
		case "BD_ACTOR":
			// The recorder pinned the actor for every child (container.go,
			// pinnedIdentity), and the config-list golden carries it as the
			// environment override bd reports. The shim reads the actor only for
			// its config answers, so a row of another verb runs without it: a
			// handler that starts reading the actor is not handed one by the
			// fixture (gt-ec6vd).
			if verbOf(argv) == "config" {
				return fixtureActor
			}
		}
		return ""
	}
	env, stdout, stderr := differentialEnv(argv, getenv, town)
	env.Handlers = handlers
	return env, stdout, stderr, st
}

// fixtureDrainTimeout bounds a fixture server's shutdown. A handler that never
// returns fails the row that started it instead of hanging the package.
const fixtureDrainTimeout = 5 * time.Second

// closeFixtureServer stops a fixture's tracker server without
// httptest.Server.Close: that Close calls http.DefaultTransport's
// CloseIdleConnections, so one parallel row finishing closes the pooled
// connection another row's request is on (gt-2wuzbs). Shutdown closes this
// fixture's listener and idle connections and then waits for the handler in
// flight to finish, as httptest.Server.Close does; http.Server.Close would
// instead close the connection under that handler (gt-rzgkrw). Only this
// server's connections are closed; the default transport's pool is left alone.
func closeFixtureServer(ts *httptest.Server, drain time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), drain)
	defer cancel()
	return ts.Config.Shutdown(ctx)
}

// TestAFinishedFixturesCleanupLeavesThePoolsIdleConnection: the fixture servers
// of parallel rows pool their connections in http.DefaultTransport, so a
// fixture's cleanup must close its own server and nothing shared. A connection
// pooled to a live fixture server is still reused after a sibling fixture's
// cleanup has run.
func TestAFinishedFixturesCleanupLeavesThePoolsIdleConnection(t *testing.T) {
	t.Parallel()
	env, _, _, _ := fixtureEnvWithStore(t, newTown(t, routeFixture), nil, []string{"list"})
	url := env.Getenv("TRACKER_URL")

	// healthz carries no token, so the probe measures the connection rather
	// than the fixture store.
	probe := func(t *testing.T, trace *httptrace.ClientTrace) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, url+"/healthz", nil)
		if err != nil {
			t.Fatalf("building the probe request: %v", err)
		}
		if trace != nil {
			req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
		}
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatalf("the probe request to %s: %v", url, err)
		}
		// Drained to EOF and closed, so the transport returns the connection to
		// the idle pool the next probe draws from.
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			t.Fatalf("draining the probe response: %v", err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Fatalf("closing the probe response: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("the probe request to %s = %d, want 200", url, resp.StatusCode)
		}
	}
	probe(t, nil)

	// A sibling fixture finishes in its own scope, running exactly the cleanup
	// fixtureEnvWithStore registers.
	t.Run("a sibling fixture finishes", func(t *testing.T) {
		fixtureEnvWithStore(t, newTown(t, routeFixture), nil, []string{"list"})
	})

	var reused bool
	probe(t, &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused },
	})
	if !reused {
		t.Error("the probe after a sibling fixture's cleanup opened a new connection: the cleanup closed the pooled one")
	}
}

// TestAFixtureServersShutdownWaitsForTheHandlerInFlight: httptest.Server.Close
// blocks until the requests in flight on that server have completed, and a
// fixture's cleanup owes the same drain. A shutdown that closed the http.Server
// instead would return with the handler still running and cut its response off
// (gt-rzgkrw). The drain is bounded, so the wait reports its bound rather than
// returning as if the server were quiescent.
func TestAFixtureServersShutdownWaitsForTheHandlerInFlight(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{})
	release := make(chan struct{})
	var released sync.Once
	releaseHandler := func() { released.Do(func() { close(release) }) }

	//testpolicy:allow no-network — the fixture server is in-process and dialed on loopback; nothing leaves the test
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	// The cleanup never calls httptest.Server.Close, whose
	// CloseIdleConnections would reach the default transport of every other
	// row in the package (gt-2wuzbs).
	t.Cleanup(func() {
		releaseHandler()
		if err := ts.Config.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("closing the fixture server's http.Server: %v", err)
		}
	})

	answered := make(chan error, 1)
	go func() {
		resp, err := http.Get(ts.URL)
		if err != nil {
			answered <- err
			return
		}
		_, err = io.Copy(io.Discard, resp.Body)
		if closeErr := resp.Body.Close(); err == nil {
			err = closeErr
		}
		answered <- err
	}()
	<-entered

	// An already expired bound: the handler is still in flight, so a shutdown
	// that drains reports the bound instead of returning at once.
	if err := closeFixtureServer(ts, time.Nanosecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutting the fixture server down with a handler in flight = %v, want %v", err, context.DeadlineExceeded)
	}

	// The bound ends the wait, not the request: the handler still answers.
	releaseHandler()
	if err := <-answered; err != nil {
		t.Fatalf("the request in flight when the fixture shut down: %v", err)
	}
}

// TestFixtureEnvNamesTheActorOnlyOnAConfigRow: the recorder pinned BD_ACTOR for
// every child, but the shim reads it only for its config answers, so only a
// config row is replayed with it. A row of another verb runs without, so a
// handler that starts reading the actor is not silently answered by the fixture
// (gt-ec6vd).
func TestFixtureEnvNamesTheActorOnlyOnAConfigRow(t *testing.T) {
	t.Parallel()
	fixture, _ := readFixture(t)
	town := newTown(t, routeFixture)
	tests := []struct {
		name string
		argv []string
		want string
	}{
		{name: "a config row names the recorder's actor", argv: []string{"config", "list"}, want: fixtureActor},
		{name: "another verb's row names no actor", argv: []string{"show", "fx-1"}, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, _, _ := fixtureEnv(t, town, fixture, tc.argv)
			if got := env.Getenv("BD_ACTOR"); got != tc.want {
				t.Errorf("BD_ACTOR = %q, want %q", got, tc.want)
			}
		})
	}
}

// differentialEnv is the Env both runs share: the town as working directory, no
// bd.real to fall through to, and the answer captured. The caller sets Handlers.
func differentialEnv(argv []string, getenv func(string) string, town string) (Env, *bytes.Buffer, *bytes.Buffer) {
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	return Env{
		Args:   argv,
		Getenv: getenv,
		Getwd:  func() (string, error) { return town, nil },
		Executable: func() (string, error) {
			return "", errors.New("the differential test has no bd.real")
		},
		Run: func(string, []string) error {
			return errors.New("the differential test never runs bd.real")
		},
		Stdout: stdout,
		Stderr: stderr,
	}, stdout, stderr
}

// runInShim is a run that answers argv through Main against town, with the
// handlers the test registered and the answer and the shim's stderr captured.
func runInShim(t *testing.T, town string, handlers map[string]Handler) func([]string) ([]byte, []byte, int, error) {
	t.Helper()
	return func(argv []string) ([]byte, []byte, int, error) {
		env, stdout, stderr := differentialEnv(argv, func(string) string { return "" }, town)
		env.Handlers = handlers
		code := Main(env)
		return stdout.Bytes(), stderr.Bytes(), code, nil
	}
}

// fixtureHealth is a tracker store that answers the server's probes.
type fixtureHealth struct{}

func (fixtureHealth) Ping(context.Context) error       { return nil }
func (fixtureHealth) WriteProbe(context.Context) error { return nil }

// fixtureStore is the fixture's in-process tracker store: storetest.Fake, plus
// the two parts of the store the bd goldens read that the fake does not model.
// The configuration starts empty and the events feed stays empty, as the
// recorder's imported database was: bd init seeds the configuration defaults
// (the shim carries them) and the import wrote no journal records, which is
// why the config-list and events-tail goldens read as they do.
type fixtureStore struct {
	*storetest.Fake
	mu     sync.Mutex
	config map[string]string
}

// ConfigGet returns the key's value; ok is false when the fixture has none.
func (s *fixtureStore) ConfigGet(_ context.Context, key string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.config[key]
	return v, ok, nil
}

// ConfigSet stores the key's value, as the tracker's configuration table does.
func (s *fixtureStore) ConfigSet(_ context.Context, key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.config[key] = value
	return nil
}

// EventsAfter answers the empty journal the fixture's import left: the fixture
// seeds beads through the fake, which records no journal events.
func (*fixtureStore) EventsAfter(context.Context, int64, int) (api.EventsPage, error) {
	return api.EventsPage{Events: []api.Event{}}, nil
}
