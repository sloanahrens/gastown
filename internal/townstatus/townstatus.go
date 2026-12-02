// Package townstatus holds the town's runtime status model and the code that
// gathers it. The cobra command in internal/cmd binds flags, calls Gather and
// prints (gt-638go.10).
//
// It is a leaf package, so any in-process caller can share the model; it
// imports no command and no daemon. It is separate from internal/townhealth,
// which owns the health verdict the daemon writes every tick: that package's
// Settings type is embedded in internal/config, so a status gatherer living
// there could not import config.
package townstatus

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/crew"
	"github.com/steveyegge/gastown/internal/doltserver"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/mail"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/seatfacts"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/tmux"
	"github.com/steveyegge/gastown/internal/util"
	"github.com/steveyegge/gastown/internal/workspace"
)

// Options are Gather's inputs: what to read, plus the answers that come from
// the caller rather than the town.
type Options struct {
	// TownRoot is the workspace root. Empty means find it from the working
	// directory.
	TownRoot string
	// Fast skips the beads prefetch and the mail lookups, rendering
	// runtime-only status. Gather also turns it on by itself when another
	// status run holds the detail lock.
	Fast bool
	// Registry names sessions and rig prefixes. Nil is the default registry.
	Registry *session.PrefixRegistry
	// DaemonProbe reports whether the daemon is running and its PID. The
	// daemon package owns that answer and has to stay free to import this
	// one, so the caller supplies the probe — cmd passes daemon.IsRunning.
	// Nil leaves Daemon unset.
	DaemonProbe func(townRoot string) (bool, int, error)
	// DNDProbe reads the invoking agent's notification state from townRoot,
	// nil outside an agent context. DND describes the caller, not the town,
	// so the caller supplies it — cmd passes detectCurrentDNDStatus. Nil
	// leaves DND unset.
	DNDProbe func(townRoot string) *DNDInfo
	// CommitAdvisoriesProbe reads the databases the compactor found over its
	// commit line from townRoot. The daemon owns that record, and this package
	// may not import the daemon, so the caller supplies the probe — cmd passes
	// a wrapper over daemon.LoadCompactorAdvisories. Nil leaves the field
	// empty.
	CommitAdvisoriesProbe func(townRoot string) []CommitAdvisoryInfo
	// SeatFacts reads a polecat seat's intent-record facts from townRoot. Nil
	// is seatfacts.Read; a test replaces it to supply a record instead of
	// writing one into a town.
	SeatFacts func(townRoot string, s intent.Seat) (seatfacts.Facts, error)
}

// Gather reads the town's runtime status: the registered rigs and their
// agents, the town-level agents, and the daemon, Dolt, tmux, gate-slot and
// health probes beside them. Everything it returns is data; printing is the
// caller's job.
func Gather(opts Options) (TownStatus, error) {
	townRoot := opts.TownRoot
	if townRoot == "" {
		found, err := workspace.FindFromCwdOrError()
		if err != nil {
			return TownStatus{}, fmt.Errorf("not in a Gas Town workspace: %w", err)
		}
		townRoot = found
	}
	reg := opts.Registry
	if reg == nil {
		reg = session.DefaultRegistry()
	}

	fast := opts.Fast
	skipBeadsPrefetch := false
	if !fast {
		if release, ok := tryDetailLock(townRoot); ok {
			defer release()
		} else {
			fast = true
			skipBeadsPrefetch = true
		}
	}

	// Load town config
	townConfigPath := constants.MayorTownPath(townRoot)
	townConfig, err := config.LoadTownConfig(townConfigPath)
	if err != nil {
		// Try to continue without config
		townConfig = &config.TownConfig{Name: filepath.Base(townRoot)}
	}

	// Load rigs config. A missing file is an empty town; a file that does not
	// parse is damage and must surface, not be rendered as a rigless
	// dashboard (gt-52mgl).
	rigsConfigPath := constants.MayorRigsPath(townRoot)
	rigsConfig, err := config.LoadRigsConfigOrEmpty(rigsConfigPath)
	if err != nil {
		return TownStatus{}, fmt.Errorf("loading rigs config: %w", err)
	}

	// Load town settings for agent display info
	townSettings, _ := config.LoadOrCreateTownSettings(config.TownSettingsPath(townRoot))

	// Create rig manager
	g := git.NewGit(townRoot)
	mgr := rig.NewManager(townRoot, rigsConfig, g)

	// Create tmux instance for runtime checks
	t := tmux.NewTmux()

	// Pre-fetch all tmux sessions and verify agent liveness for O(1) lookup.
	// A Gas Town session is only considered "running" if the agent process is
	// alive inside it, not merely if the tmux session exists. This prevents
	// zombie sessions (tmux alive, agent dead) from showing as running.
	// See: gt-bd6i3
	allSessions := make(map[string]bool)
	var livenessUnknown []string
	if sessions, err := t.ListSessions(); err == nil {
		var sessionMu sync.Mutex
		var sessionWg sync.WaitGroup
		for _, s := range sessions {
			if reg.IsKnownSession(s) {
				sessionWg.Add(1)
				go func(name string) {
					defer sessionWg.Done()
					// A failed liveness query is unknown, not dead: show
					// the session as present rather than hide it (gt-fcxe9.1).
					alive, aliveErr := t.IsAgentAliveChecked(name)
					sessionMu.Lock()
					if aliveErr != nil {
						alive = true
						livenessUnknown = append(livenessUnknown, name)
					}
					allSessions[name] = alive
					sessionMu.Unlock()
				}(s)
			} else {
				allSessions[s] = true
			}
		}
		sessionWg.Wait()
	}

	// Discover rigs
	rigs, err := mgr.DiscoverRigs()
	if err != nil {
		return TownStatus{}, fmt.Errorf("discovering rigs: %w", err)
	}

	// Agents is initialized (rather than left nil) so the JSON field stays an
	// array; town-level agents are never registered, so it stays empty.
	status := TownStatus{Name: townConfig.Name, Location: townRoot, Agents: []AgentRuntime{}, Rigs: make([]RigStatus, len(rigs))}

	// Pre-fetch agent beads across all rig-specific beads DBs. If another status
	// process already holds the detail lock, skip this Dolt-heavy section and
	// render runtime-only status instead of amplifying the query storm.
	allAgentBeads := make(map[string]*beads.Issue)
	allHookBeads := make(map[string]*beads.Issue)

	if !skipBeadsPrefetch {
		// Town-level agent beads first, then one database per rig, all read in parallel.
		townBeadsPath := beads.GetTownBeadsPath(townRoot)
		dbs := []agentBeadsDB{{path: townBeadsPath, client: beads.New(townBeadsPath)}}
		for _, r := range rigs {
			rigBeadsPath := filepath.Join(r.Path, "mayor", "rig")
			dbs = append(dbs, agentBeadsDB{path: rigBeadsPath, client: beads.New(rigBeadsPath)})
		}
		allAgentBeads, allHookBeads = collectAgentBeads(&status, dbs, &hookRecordSource{townRoot: townRoot, read: opts.SeatFacts})
	}

	// Create mail router for inbox lookups
	mailRouter := mail.NewRouter(townRoot, reg)

	// Load overseer config
	var overseerInfo *OverseerInfo
	if overseerConfig, err := config.LoadOrDetectOverseer(townRoot); err == nil && overseerConfig != nil {
		overseerInfo = &OverseerInfo{
			Name:     overseerConfig.Name,
			Email:    overseerConfig.Email,
			Username: overseerConfig.Username,
			Source:   overseerConfig.Source,
		}
		// Get overseer mail count (skip in --fast mode)
		if !fast {
			if mailbox, err := mailRouter.GetMailbox("overseer"); err == nil {
				_, unread, _ := mailbox.Count()
				overseerInfo.UnreadMail = unread
			}
		}
	}

	// Build status - fetch every rig in parallel
	var dnd *DNDInfo
	if opts.DNDProbe != nil {
		dnd = opts.DNDProbe(townRoot)
	}
	status.Overseer = overseerInfo
	status.DND = dnd
	status.HealthLines, _, status.Health = HealthView(townRoot, time.Now())

	// Daemon status
	if opts.DaemonProbe != nil {
		if daemonRunning, daemonPid, err := opts.DaemonProbe(townRoot); err == nil {
			status.Daemon = &ServiceInfo{Running: daemonRunning, PID: daemonPid}
		}
	}

	// Dolt status
	doltCfg := doltserver.DefaultConfig(townRoot)
	if doltCfg.IsRemote() {
		status.Dolt = &DoltInfo{Remote: true, Port: doltCfg.Port}
	} else {
		doltRunning, doltPid, _ := doltserver.IsRunning(townRoot)
		port := doltCfg.Port
		if doltRunning {
			// Report the port the running server was started on, which
			// can differ from the configured one until Dolt restarts.
			if state, err := doltserver.LoadState(townRoot); err == nil && state.Port > 0 {
				port = state.Port
			}
		}
		doltInfo := &DoltInfo{
			Running: doltRunning,
			PID:     doltPid,
			Port:    port,
			DataDir: doltCfg.DataDir,
		}
		// Check if port is held by another town's Dolt
		if !doltRunning {
			if conflictPid, conflictDir := doltserver.CheckPortConflict(townRoot); conflictPid > 0 {
				doltInfo.PortConflict = true
				doltInfo.ConflictOwner = conflictDir
			}
		}
		// Stray Dolt servers: processes that are not the town's own, each with
		// the command that clears it. kill-imposters only looks at the town's
		// port, so a foreign-port leak gets `kill <pid>` instead (gt-gyw5w).
		if !fast {
			if orphans, err := util.FindOrphanDoltServers(townRoot); err == nil {
				doltInfo.Stray = strayDoltInfos(orphans, doltCfg.Port, doltCfg.DataDir)
			}
		}
		status.Dolt = doltInfo
	}
	if !fast && (status.Dolt.Remote || status.Dolt.Running) {
		readDoltCommitMeter(status.Dolt, townRoot, doltserver.CommitsLastDay)
	}
	if opts.CommitAdvisoriesProbe != nil {
		status.Dolt.CommitAdvisories = opts.CommitAdvisoriesProbe(townRoot)
	}

	// Tmux status
	socket := tmux.GetDefaultSocket()
	socketLabel := "default"
	if socket != "" {
		socketLabel = socket
	}
	tmuxInfo := &TmuxInfo{
		Socket:       socketLabel,
		SessionCount: len(allSessions),
		Running:      len(allSessions) > 0,
	}
	// Resolve socket path: /tmp/tmux-<UID>/<socket>
	tmuxInfo.SocketPath = filepath.Join(tmux.SocketDir(), socketLabel)
	if _, err := os.Stat(tmuxInfo.SocketPath); err == nil {
		tmuxInfo.Running = true
		tmuxInfo.PID = tmux.NewTmux().ServerPID()
	}
	status.Tmux = tmuxInfo

	// Container-suite gate slot: only show a line when something is
	// actually holding it (gt-bcsq). Best-effort — a lock-read failure
	// shouldn't break 'gt status'.
	status.Slot = gateSlotHolder(townRoot)

	sort.Strings(livenessUnknown)
	status.LivenessUnknown = livenessUnknown

	var wg sync.WaitGroup

	// Process all rigs in parallel
	rigActiveHooks := make([]int, len(rigs)) // Track hooks per rig for thread safety
	for i, r := range rigs {
		wg.Add(1)
		go func(idx int, r *rig.Rig) {
			defer wg.Done()

			rs := RigStatus{
				Name:         r.Name,
				Polecats:     r.Polecats,
				PolecatCount: len(r.Polecats),
			}

			// Count crew workers
			crewGit := git.NewGit(r.Path)
			crewMgr := crew.NewManager(r, crewGit, reg)
			if workers, err := crewMgr.List(); err == nil {
				for _, w := range workers {
					rs.Crews = append(rs.Crews, w.Name)
				}
				rs.CrewCount = len(workers)
			}

			// Run hooks and agents discovery concurrently within this rig.
			// Each was previously sequential; now they overlap since they use
			// independent bd/beads calls.
			var rigWg sync.WaitGroup

			// Discover hooks for all agents in this rig
			// In --fast mode, skip expensive handoff bead lookups. Hook info comes from
			// preloaded agent beads via discoverRigAgents instead.
			if !fast {
				rigWg.Add(1)
				go func() {
					defer rigWg.Done()
					rs.Hooks = discoverRigHooks(r, rs.Crews)
				}()
			}

			// Discover runtime state for all agents in this rig
			// (uses preloaded maps, so it's fast — but run concurrently with hooks)
			rigWg.Add(1)
			go func() {
				defer rigWg.Done()
				rs.Agents = discoverRigAgents(reg, allSessions, r, rs.Crews, allAgentBeads, allHookBeads, mailRouter, fast)
			}()

			rigWg.Wait()

			rigActiveHooks[idx] = countActiveHooks(rs.Agents)

			status.Rigs[idx] = rs
		}(i, r)
	}

	wg.Wait()

	// Enrich agents with runtime info — inspect actual running processes
	for i := range status.Rigs {
		for j := range status.Rigs[i].Agents {
			a := &status.Rigs[i].Agents[j]
			alias, info := resolveAgentDisplay(townSettings, a.Role, a.Session, a.Running)
			a.AgentAlias = alias
			a.AgentInfo = info
		}
	}

	// Aggregate summary (after parallel work completes)
	for i, rs := range status.Rigs {
		status.Summary.PolecatCount += rs.PolecatCount
		status.Summary.CrewCount += rs.CrewCount
		status.Summary.ActiveHooks += rigActiveHooks[i]
	}
	status.Summary.RigCount = len(rigs)

	return status, nil
}

// agentBeadsDB is one bead database Gather reads agent beads from.
type agentBeadsDB struct {
	path   string
	client *beads.Beads
}

// hookRecordSource is where a polecat seat's intent record is read: the town
// its record lives under and the read itself. A nil read is seatfacts.Read,
// which is the read every Gather that names none leaves here.
type hookRecordSource struct {
	townRoot string
	read     func(townRoot string, s intent.Seat) (seatfacts.Facts, error)
}

// facts reads the seat's record through the source's read, or seatfacts.Read
// when the caller named none.
func (src *hookRecordSource) facts(s intent.Seat) (seatfacts.Facts, error) {
	if src.read == nil {
		return seatfacts.Read(src.townRoot, s)
	}
	return src.read(src.townRoot, s)
}

// hookBead answers the hook, state and cleanup status an agent bead's polecat seat resolves to,
// and reports whether the bead may be published. An answered record writes its work bead, state
// and cleanup status onto issue; an empty or silent one keeps the bead's values, so a seat with
// finished work never reads as free. A record that cannot be read, or whose work bead is not a
// bead id, names its path in status.AgentBeadsUnread and publishes nothing for the seat; another
// role's bead is never read.
func (src *hookRecordSource) hookBead(id string, issue *beads.Issue, status *TownStatus, mu *sync.Mutex) (hookID string, known bool) {
	// Use the HookBead field from the database column; fall back for legacy beads.
	hookID = issue.HookBead
	if hookID == "" {
		if fields := beads.ParseAgentFields(issue.Description); fields != nil {
			hookID = fields.HookBead
		}
	}
	if src == nil {
		return hookID, true
	}
	rig, role, name, ok := beads.ParseAgentBeadID(id)
	if !ok || role != constants.RolePolecat {
		return hookID, true
	}
	seat := intent.Seat{Rig: rig, Role: role, Name: name}
	// unread names the seat's record on the status and publishes nothing for it.
	unread := func() (string, bool) {
		mu.Lock()
		status.AgentBeadsUnread = append(status.AgentBeadsUnread, seat.Path(src.townRoot))
		mu.Unlock()
		return "", false
	}
	facts, err := src.facts(seat)
	if err != nil {
		return unread()
	}
	fields, answered := polecat.AgentFieldsFromFacts(facts)
	if answered {
		if fields.HookBead != "" {
			// The work bead comes from a record file, so it must have the shape
			// of a bead id before it is read as one (gt-ejojbn).
			if !beads.IsValidBeadID(fields.HookBead) {
				return unread()
			}
			issue.HookBead = fields.HookBead
			hookID = fields.HookBead
		}
		// ResolveAgentState reads the description's agent_state before the
		// column, so the record's state is written there to be the one the
		// status shows; the same write carries the record's cleanup status.
		// Re-formatting preserves the fields ParseAgentFields models.
		parsed := beads.ParseAgentFields(issue.Description)
		parsed.AgentState = fields.AgentState
		parsed.HookBead = hookID
		parsed.CleanupStatus = fields.CleanupStatus
		issue.Description = beads.FormatAgentDescription(issue.Title, parsed)
	}
	return hookID, true
}

// collectAgentBeads reads every database's agent beads and the beads on their
// hooks, in parallel, and returns the merged maps. The path of a database whose
// agent read or hooked-bead read failed, and of a polecat seat whose record
// could not be read, is left, sorted, in status.AgentBeadsUnread (gt-s5twej):
// those agents are unknown, not absent. src supplies polecats' hooks from their
// intent records; a nil src keeps the agent beads alone.
func collectAgentBeads(status *TownStatus, dbs []agentBeadsDB, src *hookRecordSource) (agents, hooks map[string]*beads.Issue) {
	agents = make(map[string]*beads.Issue)
	hooks = make(map[string]*beads.Issue)
	var mu sync.Mutex // Protects agents, hooks and status.AgentBeadsUnread
	var wg sync.WaitGroup
	for _, db := range dbs {
		wg.Add(1)
		go func(db agentBeadsDB) {
			defer wg.Done()
			found := readAgentBeads(status, db.client, db.path, &mu)
			var hookIDs []string
			for id, issue := range found {
				hookID, known := src.hookBead(id, issue, status, &mu)
				mu.Lock()
				if known {
					agents[id] = issue
					if hookID != "" {
						hookIDs = append(hookIDs, hookID)
					}
				}
				mu.Unlock()
			}
			if len(hookIDs) == 0 {
				return
			}
			hookBeads, err := db.client.ShowMultiple(hookIDs)
			mu.Lock()
			defer mu.Unlock()
			if err != nil && !errors.Is(err, beads.ErrNotFound) {
				status.AgentBeadsUnread = append(status.AgentBeadsUnread, db.path)
			}
			for id, issue := range hookBeads {
				hooks[id] = issue
			}
		}(db)
	}
	wg.Wait()
	sort.Strings(status.AgentBeadsUnread)
	return agents, hooks
}

// readAgentBeads returns db's agent beads and, when the read failed, records
// path on status as unread: those agents are unknown, not absent (gt-s5twej).
// A bd answer of not found is an absence, not a failed read, and stays unmarked.
func readAgentBeads(status *TownStatus, db *beads.Beads, path string, mu *sync.Mutex) map[string]*beads.Issue {
	agents, err := db.ListAgentBeads()
	if err == nil {
		return agents
	}
	if errors.Is(err, beads.ErrNotFound) {
		return nil
	}
	mu.Lock()
	status.AgentBeadsUnread = append(status.AgentBeadsUnread, path)
	mu.Unlock()
	return nil
}

// countActiveHooks counts the agents with pinned work. It uses the same
// definition as AgentRuntime.HasWork (an agent bead with a HookBead) rather
// than the handoff-bead hooks, which only exist in detailed mode, so the
// count is the same in fast mode.
func countActiveHooks(agents []AgentRuntime) int {
	active := 0
	for _, a := range agents {
		if a.HasWork {
			active++
		}
	}
	return active
}

// CountRunningAgents returns how many agents in s have a running session,
// counting the town-level agents and every rig's.
func CountRunningAgents(s TownStatus) int {
	count := 0
	for _, a := range s.Agents {
		if a.Running {
			count++
		}
	}
	for _, r := range s.Rigs {
		for _, a := range r.Agents {
			if a.Running {
				count++
			}
		}
	}
	return count
}
