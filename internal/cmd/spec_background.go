package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/imagedrift"
	"github.com/steveyegge/gastown/internal/installpending"
	"github.com/steveyegge/gastown/internal/sandbox"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/specdispatch"
	"github.com/steveyegge/gastown/internal/workspace"
)

// Background slings (gt-5h70s).
//
// A sling spawns a worktree and a session and takes from one to five minutes on
// a loaded host, and the tick used to wait for its slowest sling before the
// next tick could start. With --background-slings the tick reads the board,
// plans, and returns; each sling it planned comes back in the report as a
// specSlingJob, and the daemon runs it as `gt spec sling --job`, tracking it in
// its in-flight set. The daemon hands that set back to every later tick
// (--in-flight) so the tick neither slings a running bead again nor hands out a
// seat a running sling is filling.

// specSlingJob is one sling the tick planned: the seat it chose and the
// decisions the sling needs from the tick, which the sling does not read again.
type specSlingJob struct {
	Bead      string `json:"bead"`
	Rig       string `json:"rig"`
	Agent     string `json:"agent"`
	Reason    string `json:"reason,omitempty"`
	Resume    string `json:"resume,omitempty"`
	Gone      string `json:"gone,omitempty"`
	ShapeNote string `json:"shape_note,omitempty"`
	// OverrunNote is the overrun-stop flag the sling writes on its bead once it
	// has dispatched it (gt-b9j3o.4): the tick that planned the sling decided
	// the box, and the job carries the answer to the process that runs it.
	OverrunNote string                  `json:"overrun_note,omitempty"`
	Run         specdispatch.FormulaRun `json:"run"`
	// LockTimeouts is the consecutive assignee-lock-timeout count the tick read
	// on the bead, so the sling that runs later adds to the same run rather
	// than starting from a count it did not read (gt-a4cdcd).
	LockTimeouts int `json:"lock_timeouts,omitempty"`
	// Contention is the schedule the tick read on the bead, so the job that
	// runs later adds to the same run rather than starting every loss at
	// attempt one (gt-kmkpao).
	Contention *specdispatch.ContentionState `json:"contention,omitempty"`
	// InheritedNote is the inheritance note the tick planned the sling with (gt-y0qnqh).
	InheritedNote string `json:"inherited_note,omitempty"`
}

// specInFlight is a running sling as the daemon hands it to the tick: the
// bead and the seat it occupies, and when it started. A sling has no session
// until it is well under way, so its start is the only spawn the roster cannot
// show (gt-vames). A zero Started is a sling with no start time: it still takes
// its seat.
type specInFlight struct {
	Bead    string    `json:"bead"`
	Rig     string    `json:"rig"`
	Agent   string    `json:"agent"`
	Started time.Time `json:"started,omitzero"`
}

var (
	specDispatchBackground bool
	specDispatchInFlight   string
	specSlingJobJSON       string
	// specSlingCensusPath is the --census-path the daemon passes: where this
	// sling writes the bd calls it made, for the daemon to fold into its census
	// line. Empty is a sling run by hand, which reports to no one (gt-3y319).
	specSlingCensusPath string
	// specSlingDetailCacheOwner is the daemon the sling's duplicate check reads
	// the design/notes cache for: the daemon passes the owner it named its
	// ticks with, since the tick that planned the sling is the one that filled
	// the cache (gt-nebs9).
	specSlingDetailCacheOwner string
)

var specSlingCmd = &cobra.Command{
	Use:    "sling",
	Short:  "Run one sling a spec-dispatcher tick planned (run by the daemon)",
	Hidden: true,
	Long: `Run one sling the tick handed back under --background-slings.

The job is the JSON object the tick printed for it. The sling is made as the
tick would have made it, and the report on stdout carries what the tick's
report carries for a sling: the dispatched, skipped or failed entry, and the
label and notes a failed sling owes its bead.`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE:         runSpecSling,
}

func init() {
	specDispatchCmd.Flags().BoolVar(&specDispatchBackground, "background-slings", false, "Plan the slings and hand them back in the report instead of running them")
	specDispatchCmd.Flags().StringVar(&specDispatchInFlight, "in-flight", "", "JSON list of the slings still running from earlier ticks ({bead, rig, agent})")
	specSlingCmd.Flags().StringVar(&specSlingJobJSON, "job", "", "The sling job, as the tick's report printed it")
	specSlingCmd.Flags().StringVar(&specSlingCensusPath, "census-path", "", "Write the sling's bd census rows to this file at exit")
	specSlingCmd.Flags().StringVar(&specSlingDetailCacheOwner, "detail-cache-owner", "",
		"The daemon whose design/notes cache the duplicate check reads (the daemon sets it)")
	specCmd.AddCommand(specSlingCmd)
}

// parseSpecInFlight reads the --in-flight value: empty is none.
func parseSpecInFlight(raw string) ([]specInFlight, error) {
	if raw == "" {
		return nil, nil
	}
	var out []specInFlight
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("reading --in-flight: %w", err)
	}
	return out, nil
}

// specInFlightByAgent counts the running slings per agent. It is the one
// counter of the in-flight term: specLiveWithInFlight adds it to the roster's
// live count for the seat choice, and the tick line names the same count apart
// from the roster, so the two cannot disagree (gt-la4r78).
func specInFlightByAgent(inFlight []specInFlight) map[string]int {
	if len(inFlight) == 0 {
		return nil
	}
	out := make(map[string]int, len(inFlight))
	for _, f := range inFlight {
		out[f.Agent]++
	}
	return out
}

// specSlingSeats is what the tick knows of the seats its running slings may
// fill: the beads a roster seat hooks, the seats with a live session (rig/polecat)
// and the assignee of a sling's bead.
type specSlingSeats struct {
	Hooked   map[string]bool
	Live     map[string]bool
	Assignee func(bead string) string // "" when none or unreadable; nil names none
}

// specHookedKey is the key of one seat's hook in specSlingSeats.Hooked: the
// agent the seat runs on and the bead its hook names. A bead id alone is not
// enough, since a seat on agent A hooking gt-x says nothing of a running sling
// for gt-x on agent B (gt-s0p4q0).
func specHookedKey(agent, bead string) string {
	return agent + "\x00" + bead
}

// hooks reports whether a roster seat on agent hooks bead.
func (s specSlingSeats) hooks(agent, bead string) bool {
	return s.Hooked[specHookedKey(agent, bead)]
}

// namesLiveSeat reports whether a sling's bead is assigned to a polecat with a
// live session: the sling took that seat, which the roster counts (gt-7vmtta).
func (s specSlingSeats) namesLiveSeat(bead string) bool {
	if s.Assignee == nil {
		return false
	}
	rig, polecat, ok := strings.Cut(s.Assignee(bead), "/polecats/")
	return ok && polecat != "" && s.Live[rig+"/"+polecat]
}

// specSlingAssignees reads a running sling's bead for its assignee, once per bead
// per tick, so the counts share one read. A bead that cannot be read has no
// assignee, and its sling is added as before (the read-failure row is gt-txe9ew).
func specSlingAssignees(show func(beadID string) (specdispatch.Spec, error)) func(bead string) string {
	memo := map[string]string{}
	return func(bead string) string {
		if a, ok := memo[bead]; ok {
			return a
		}
		var a string
		if show != nil {
			if s, err := show(bead); err == nil {
				a = s.Assignee
			}
		}
		memo[bead] = a
		return a
	}
}

// specInFlightAdded is the running slings that add a seat: those whose bead no
// roster seat hooks and whose assignee names no live seat. Either one makes the
// sling that seat, so adding it would count one polecat twice when the roster
// counts that seat (gt-75fma5, gt-7vmtta). Dropping it adds no count, so a
// roster that holds no count for the seat leaves its agent below the seats it
// fills. A sling that matches neither is still added: it is filling a seat the
// roster cannot show yet. A seat whose hook could not be read carries no bead in
// Hooked, so a sling for that bead is added as before.
func specInFlightAdded(inFlight []specInFlight, seats specSlingSeats) []specInFlight {
	if len(inFlight) == 0 {
		return nil
	}
	out := make([]specInFlight, 0, len(inFlight))
	for _, f := range inFlight {
		if seats.hooks(f.Agent, f.Bead) || seats.namesLiveSeat(f.Bead) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// specLiveWithInFlight is the roster's live count with each running sling that
// adds a seat (specInFlightAdded) added to its agent: the sling is filling a
// seat the roster may not show yet. A seat the roster shows without naming the
// sling's bead — its hook not recorded yet — is still counted twice until the
// sling returns; that errs toward fewer slings, and the sling is the slow part
// either way. A sling specInFlightAdded drops adds nothing, so a roster that
// holds no count for that seat returns its agent's count unraised — 0 when the
// roster counts the agent nowhere — and the tick may admit more slings than the
// roster justifies (om cf30c266b5a1).
func specLiveWithInFlight(live map[string]int, seats specSlingSeats, inFlight []specInFlight) map[string]int {
	extra := specInFlightByAgent(specInFlightAdded(inFlight, seats))
	if extra == nil {
		return live
	}
	out := maps.Clone(live)
	if out == nil {
		out = map[string]int{}
	}
	for agent, n := range extra {
		out[agent] += n
	}
	return out
}

// specHeldSeats names every seat the tick's count holds: the roster's seats
// (with the draining ones already beside them) and each running sling
// specLiveWithInFlight added to Live. A sling whose bead a roster seat hooks
// added no seat, so it names none here either, and the list has one entry per
// seat the count took (gt-5y87fp).
func specHeldSeats(roster specRoster, seats specSlingSeats, inFlight []specInFlight) []specdispatch.HeldSeat {
	held := append([]specdispatch.HeldSeat(nil), roster.Held...)
	for _, f := range specInFlightAdded(inFlight, seats) {
		name := f.Bead
		if f.Rig != "" {
			name = f.Rig + "/" + f.Bead
		}
		held = append(held, specdispatch.HeldSeat{Agent: f.Agent, Name: name, State: specdispatch.SeatStateInFlight(f.Bead)})
	}
	return held
}

// specNewestSpawn is the spawn the min_spawn_gap stagger measures from: the
// newer of the newest polecat the roster shows and the newest running sling's
// start. The roster lacks a sling that has not spawned yet, so without the start
// a tick would plan another sling a moment after the last one (gt-vames).
func specNewestSpawn(rosterNewest time.Time, inFlight []specInFlight) time.Time {
	newest := rosterNewest
	for _, f := range inFlight {
		if f.Started.After(newest) {
			newest = f.Started
		}
	}
	return newest
}

// specHandOffPendingSlings puts the tick's planned slings in the report as
// jobs, and as dispatched entries so the tick's own accounting (the dispatch
// health, the idle run) sees a tick that dispatched. The sling's own report
// follows when the daemon has run it.
func specHandOffPendingSlings(env specDispatchEnv, pending []specPendingSling, report *specDispatchReport) {
	for _, p := range pending {
		entry := p.entry
		// A sling refused for the lagging image a moment ago holds the ones
		// behind it: no job process is started for them (gt-uisom).
		held, line, note := env.imageDriftSkip(p.id, p.seat.Agent)
		if held {
			entry.Line = line
			specApplyOutcome(env, report, specSlingOutcome{kind: specSlingSkipped, entry: entry})
			continue
		}
		entry.Line = fmt.Sprintf("%s: sling to %s on %s (%s) started in the background", p.id, p.c.Rig, p.seat.Agent, p.seat.Reason)
		if note != "" {
			entry.Line += " (" + note + ")"
		}
		entry.Line += p.inheritedNote
		report.Dispatched = append(report.Dispatched, entry)
		report.Pending = append(report.Pending, specSlingJob{
			Bead: p.id, Rig: p.c.Rig, Agent: p.seat.Agent, Reason: p.seat.Reason,
			Resume: p.resume, Gone: p.gone, ShapeNote: p.shapeNote, OverrunNote: p.overrunNote,
			LockTimeouts: p.lockTimeouts, Contention: p.contention, Run: p.c.Run, InheritedNote: p.inheritedNote,
		})
	}
}

// pending is the job as the sling stage runs it.
func (j specSlingJob) pending() specPendingSling {
	spec := specdispatch.Spec{ID: j.Bead}
	p := specPendingSling{
		c:            specCandidate{Spec: spec, Rig: j.Rig, Run: j.Run},
		id:           j.Bead,
		seat:         specdispatch.SeatChoice{Agent: j.Agent, Reason: j.Reason},
		resume:       j.Resume,
		gone:         j.Gone,
		shapeNote:    j.ShapeNote,
		overrunNote:  j.OverrunNote,
		lockTimeouts: j.LockTimeouts,
		contention:   j.Contention,
		entry:        specDispatchEntry{Bead: j.Bead, Rig: j.Rig, Agent: j.Agent},
	}
	p.inheritedNote = j.InheritedNote
	return p
}

// runSpecSlingJob makes one planned sling and reports it as the tick would
// have: through specSlingOne and specApplyOutcome, so a deferral, a failure and
// the label and notes a failure owes are the foreground ones.
func runSpecSlingJob(env specDispatchEnv, job specSlingJob) specDispatchReport {
	report := specDispatchReport{}
	// An install that started after the tick planned this job stops it, as the
	// holds specSlingHold reads do (gt-2rp64).
	if hold, errLine := env.installPendingStop(); hold != "" || errLine != "" {
		report.Hold = hold
		if errLine != "" {
			report.Errors = append(report.Errors, errLine)
		}
		return report
	}
	o := specSlingOne(env, job.pending())
	specApplyOutcome(env, &report, o)
	report.SlingsRun = 1
	report.SlowestSling = o.took
	return report
}

// parseSpecSlingJob reads the --job value: the bead, rig and seat are the
// fields a sling cannot be made without.
func parseSpecSlingJob(raw string) (specSlingJob, error) {
	var job specSlingJob
	if err := json.Unmarshal([]byte(raw), &job); err != nil {
		return job, fmt.Errorf("--job is not a sling job: %w", err)
	}
	var missing []string
	for _, f := range []struct{ name, value string }{{"bead", job.Bead}, {"rig", job.Rig}, {"agent", job.Agent}} {
		if f.value == "" {
			missing = append(missing, f.name)
		}
	}
	if len(missing) > 0 {
		return job, fmt.Errorf("--job is not a sling job: no %s", strings.Join(missing, ", "))
	}
	return job, nil
}

// specSlingHold is the reason a planned sling is not made: a hold set after the
// tick planned it — the town-wide one, the rig's ESTOP, or the rig's dispatch
// hold (dispatch.RigHold) — stops it as it stops the tick.
func specSlingHold(townRoot, rig string) *specDispatchReport {
	if hold := dispatch.RigHold(townRoot, rig); hold != "" {
		return &specDispatchReport{Hold: hold}
	}
	return nil
}

func runSpecSling(cmd *cobra.Command, _ []string) error {
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return err
	}
	return runSpecSlingInTown(cmd, townRoot, specSlingJobJSON, specSlingCensusPath, beads.CensusSnapshotAndReset)
}

// runSpecSlingInTown runs the sling job describes and writes the bd calls it
// made to censusPath, the per-run file the daemon folds into its census line.
// The census source is a parameter so a test hands rows without a bd subprocess
// (gt-3y319).
func runSpecSlingInTown(cmd *cobra.Command, townRoot, jobJSON, censusPath string, census func() []beads.CensusRow) error {
	return runSpecSlingJobInTown(cmd, townRoot, jobJSON, censusPath, census, nil, specSlingEnv)
}

// runSpecSlingJobInTown is the job run itself. runner is the openshell runner
// this job's sandbox census uses — nil runs the openshell binary, as a sling's
// census does — and envFor builds the env the job runs with. Both are
// parameters so a test substitutes its own without a gateway or a town
// (gt-4pg3uu).
func runSpecSlingJobInTown(cmd *cobra.Command, townRoot, jobJSON, censusPath string, census func() []beads.CensusRow, runner sandbox.Runner, envFor func(townRoot, cacheOwner string, traces *specSlingTraces) specDispatchEnv) error {
	// One census of the sandbox seats for this job: the sling's seat decision
	// and its admission read the seats through the router, and share one
	// listing and one probe per seat (gt-4pg3uu). It ends with the job, so
	// nothing of it carries into the next sling the daemon runs.
	defer session.BeginSandboxCensus(runner)()
	job, err := parseSpecSlingJob(jobJSON)
	if err != nil {
		return err
	}
	report := specSlingReport(townRoot, job, envFor)
	// The census is written whatever the sling decided, held or made, since the
	// bd calls it made are real either way. A write that fails costs the census
	// and never the sling: the report carries it once (gt-3y319).
	if censusErr := specWriteSlingCensus(censusPath, census); censusErr != nil {
		report.Errors = append(report.Errors, "bd census rows not written: "+censusErr.Error())
	}
	return printSpecSlingReport(cmd, report)
}

// specSlingReport makes the sling a job describes and returns its report. A
// hold that covers the rig stops it before the sling, as it stops the tick.
func specSlingReport(townRoot string, job specSlingJob, envFor func(townRoot, cacheOwner string, traces *specSlingTraces) specDispatchEnv) specDispatchReport {
	if held := specSlingHold(townRoot, job.Rig); held != nil {
		return *held
	}
	if slingActor == "" {
		slingActor = specDispatchActor
	}
	traces := &specSlingTraces{}
	env := envFor(townRoot, specSlingDetailCacheOwner, traces)
	report := runSpecSlingJob(env, job)
	report.Notices = append(report.Notices, traces.notices()...)
	return report
}

// specSlingMake makes the sling a background sling's env runs: it is handed the
// Sling call's arguments, the call's trace and the job's one gateway listing, so
// a test drives the env's closure with a fake sling and nothing started (gt-wh4ihn).
type specSlingMake func(c specCandidate, resume string, seat specdispatch.SeatChoice, trace *session.SandboxTrace, staleSeats *specStaleSeats) (string, error)

// specSlingEnv is the env a `gt spec sling` child runs its job with, and where
// the child becomes a reader of the tick's design/notes cache: cacheOwner is
// the daemon whose tick wrote the file, so the duplicate check reads it instead
// of showing every pool bead itself (gt-nebs9). An empty owner is a child no
// daemon started, which reads no cache. The sling's phases go to stderr, so a
// sling killed at its bound leaves the phases it finished (gt-38ckgn).
func specSlingEnv(townRoot, cacheOwner string, traces *specSlingTraces) specDispatchEnv {
	return specSlingEnvWith(townRoot, cacheOwner, traces, os.Stderr,
		func(c specCandidate, resume string, seat specdispatch.SeatChoice, trace *session.SandboxTrace, staleSeats *specStaleSeats) (string, error) {
			return slingSpec(townRoot, c, resume, seat, nil, trace, newRigDockedMemo(nil), staleSeats.get(), townRegistry().PrefixForRig)
		})
}

// specSlingEnvWith is specSlingEnv with the sling itself and the writer its
// phase lines go to passed in: the env builds each Sling call's trace with
// newSpecSlingTrace, hands it and the job's one gateway listing to makeSling,
// then adds the trace's line to traces. Name and error pass through.
func specSlingEnvWith(townRoot, cacheOwner string, traces *specSlingTraces, phaseW io.Writer, makeSling specSlingMake) specDispatchEnv {
	specDetailCache.Store(specSlingDetailCacheFor(townRoot, cacheOwner))
	recordLockTimeout, clearLockTimeout := specLockTimeoutCounter(townRoot)
	recordContention, clearContention := specContentionStore(townRoot)
	// One gateway listing for this job's sling, as the tick reads one for its
	// own slings (gt-zapy97).
	staleSeats := newTownSpecStaleSeats(townRoot, traces, time.Now, specTownRunsSandboxes(townRoot))
	return specDispatchEnv{
		Annotate: func(id, key, text string) error {
			return annotateSpecOnce(beads.New(resolveBeadDirFromTownRoot(townRoot, id)), id, key, text)
		},
		AddLabel: func(id, label string) error { return poolBeadLabelAdd(townRoot, id, label) },

		RecordLockTimeout: recordLockTimeout,
		ClearLockTimeout:  clearLockTimeout,
		RecordContention:  recordContention,
		ClearContention:   clearContention,
		DropContention:    specDropContention(townRoot),
		LockTimeoutRecorded: specLockTimeoutRecorded(func(id string) beads.Client {
			return beads.New(resolveBeadDirFromTownRoot(townRoot, id))
		}),
		Sling: func(c specCandidate, resume string, seat specdispatch.SeatChoice) (string, error) {
			// Each phase is written to phaseW as it ends, so a sling killed at
			// its bound leaves the phases it finished (gt-38ckgn).
			trace := newSpecSlingTrace(time.Now, phaseW)
			name, err := makeSling(c, resume, seat, trace, staleSeats)
			traces.add(specSlingTraceLine(c.Spec.ID, seat.Agent, trace, err))
			if unguarded := trace.UnguardedBeads(); len(unguarded) > 0 {
				traces.add(fmt.Sprintf("unguarded description write: rig %s bead %s: the store gives no revision", c.Rig, unguarded[0]))
			}
			return name, err
		},
		Sleep: time.Sleep,
		Now:   time.Now,
		PendingInstall: func(now time.Time) (*installpending.Marker, error) {
			return installpending.StoreFor(townRoot).Pending(now)
		},
		Drift: imagedrift.StoreFor(townRoot),
	}
}

// specWriteSlingCensus writes the rows census hands to path, the per-run file
// the daemon named, for the daemon to fold into its census line. A sling run by
// hand has no path and writes nothing (gt-3y319).
func specWriteSlingCensus(path string, census func() []beads.CensusRow) error {
	if path == "" {
		return nil
	}
	return beads.WriteCensusSink(path, census())
}

func printSpecSlingReport(cmd *cobra.Command, report specDispatchReport) error {
	out, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	fmt.Fprintln(cmd.OutOrStdout(), string(out))
	return nil
}
