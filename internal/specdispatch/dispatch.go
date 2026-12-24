package specdispatch

import (
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dispatch"
)

// HostSafetyPrompt is the instruction every spec dispatch carries (stored as
// the sling args, which the polecat reads with its work).
const HostSafetyPrompt = "HOST SAFETY (spec dispatcher): any test of install or uninstall MUST use a temporary " +
	"INSTALL_DIR (mktemp -d) and never the real ~/.local/bin. Never run make install, gt dolt cleanup, " +
	"or rm -rf outside your worktree on this host."

// CrewOnlyLabel marks a bead only a person lands: a person hand-labels it, and
// the dispatcher never slings it (gt-k1g3e).
const CrewOnlyLabel = "crew-only"

// SplitLabel marks a bead whose scope a person or bird has cut into sibling
// beads, so the parent's work lives on them and the dispatcher never slings it
// (hq-et8bc).
const SplitLabel = "split"

// excludedLabels are the labels that keep a candidate out of the dispatcher's
// queue. It is not the dispatcher's verdict: the verdict is Eligible's, on the
// full bead, and it reads every routing decision through the shared hold rule
// (dispatch.DispatchHoldFields). A hold this list does not name — the operator
// label, the old gt:needs-human spelling, a ruling in prose — still stops the
// dispatcher there, and every label it does name Eligible would have refused
// anyway (gt-lxxo4).
//
// dispatch.HumanOnlyLabel is named here for the skip line rather than for the
// verdict: the shared rule holds it already, and a name in this list is what
// makes the refusal a board-carried line the tick prints (gt-me800).
//
// The overseer-first labels (overseer-only, operator-only, gt:needs-overseer,
// gt:needs-operator) and the plain needs-overseer and needs-operator spellings
// are named here so ReadyQueryLabels filters them server-side and the dispatcher
// never fetches them (gt-ft52x). The shared hold rule holds each one too, so
// the verdict is the same whether the query or Eligible catches it.
//
// SplitLabel is named for the verdict alone: nothing but this list holds the
// label, because a split is not a decision about who may take the bead but a
// record that its work has moved to the children. The ready query filters it
// too, so the tick has no split bead to report and never names one in its skip
// line (gt-q6zoo).
var excludedLabels = []string{"gt:ready-to-land", "needs-human", "needs-overseer", "needs-operator", SplitLabel, DispatchFailedLabel, CrewOnlyLabel, dispatch.HumanOnlyLabel, dispatch.OverseerOnlyLabel, dispatch.OperatorOnlyLabel, dispatch.NeedsOverseerLabel, dispatch.NeedsOperatorLabel, constants.LabelQuestionHeld, constants.LabelUnvetted}

// ExcludedLabels returns the labels that keep a bead from the dispatcher.
func ExcludedLabels() []string { return append([]string(nil), excludedLabels...) }

// boardCarriedLabels are the excludedLabels whose beads the ready board must
// still carry. The tick reports the refusal of a bead wearing one, and it
// cannot report a bead the board never fetched: these are the labels whose
// refusal the operator reads in the tick log, the rest is a silent pre-filter
// (gt-q6zoo, gt-k1g3e). Every one of them is still refused by Eligible.
var boardCarriedLabels = []string{DispatchFailedLabel, CrewOnlyLabel, dispatch.HumanOnlyLabel}

// BoardCarriedLabels returns the excluded labels whose beads the ready board
// must still carry. Before adding one, check that the tick reports it: a
// label here whose refusal nothing reads is noise on every tick.
func BoardCarriedLabels() []string { return append([]string(nil), boardCarriedLabels...) }

// ReadyQueryLabels are the excluded labels the ready query filters server-side
// (`bd ready --exclude-label`): ExcludedLabels minus the board-carried ones, so
// a bead the dispatcher would never take is not fetched at all (gt-q6zoo,
// gt-k1g3e).
func ReadyQueryLabels() []string {
	carried := BoardCarriedLabels()
	out := make([]string, 0, len(excludedLabels))
	for _, l := range ExcludedLabels() {
		if !hasLabel(carried, l) {
			out = append(out, l)
		}
	}
	return out
}

// BoardCarried reports whether s wears a label in BoardCarriedLabels(), which
// is what makes its refusal a line the operator sees rather than a drop.
func BoardCarried(s Spec) bool {
	for _, l := range BoardCarriedLabels() {
		if s.HasLabel(l) {
			return true
		}
	}
	return false
}

// hasLabel reports whether labels carries label, matching as HasLabel does
// (case- and space-insensitive).
func hasLabel(labels []string, label string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), strings.TrimSpace(label)) {
			return true
		}
	}
	return false
}

// DispatchTypes are the bead types the dispatcher fills a seat with: the work
// bead kinds. They are narrower than the ready board — a docs or chore bead is
// real work, but a seat filler takes only the work kinds (seat-refill's type
// whitelist, carried over with the plugin).
var dispatchTypes = []string{"task", "bug", "feature"}

// IsDispatchType reports whether t names a bead type the dispatcher takes,
// ignoring case and surrounding space.
func IsDispatchType(t string) bool {
	t = strings.ToLower(strings.TrimSpace(t))
	for _, d := range dispatchTypes {
		if t == d {
			return true
		}
	}
	return false
}

// ShapeGate values (polecat_pool.shape_gate, gt-cq5gb): what the dispatcher
// does with a candidate's shape lint before it spends a seat.
const (
	// ShapeGateOff runs no lint: shape is not a gate.
	ShapeGateOff = "off"
	// ShapeGateWarn holds a bead the lint refuses instead of slinging it: the
	// bead stays ready and wears one SHAPE comment, for the operator to shape
	// or waive (gt-f8ppx).
	ShapeGateWarn = "warn"
	// ShapeGateRefuse holds the bead like warn, and labels it needs-shape (or
	// needs-planning) so the operator's reshape queue names it.
	ShapeGateRefuse = "refuse"
)

// Eligible reports whether a ready bead is the dispatcher's to consider, and
// why not when it is not. It is the candidate filter: status open, unassigned,
// a work bead (not an epic, not a runtime family) of a dispatchable type
// (task/bug/feature), at or above maxPriority's floor, carrying none of the
// excluded labels, not submitted for landing, and asserting no hold on its own
// record (dispatch.DispatchHoldFields): a bead parked for a person or by a
// ruling is a skip here, not a sling the guard has to refuse every tick
// (gt-lxxo4). A bead mid-submission is a skip for the reason the label alone
// cannot give: gt done writes the READY TO LAND block and the
// gt:ready-to-land label in one update, and the block is the half that
// survives a label that goes missing (gt-kr5xv). The
// label spec and type feature are retired and accepted-but-ignored (gt-mmsr2),
// so neither gates a candidate: the retired type name is not what admits a
// feature bead, the type whitelist is. The shape lint runs later, on the full
// bead.
//
// maxPriority is the operator's ceiling on a candidate's priority number
// (polecat_pool.max_priority, default 2): a bead numbered higher is backlog the
// operator keeps. A negative priority is an unscored bead, which is never
// dispatched.
func Eligible(s Spec, maxPriority int) (bool, string) {
	if why := stateRefusal(s); why != "" {
		return false, why
	}
	if !IsDispatchType(s.Type) {
		return false, "type " + strings.ToLower(strings.TrimSpace(s.Type))
	}
	for _, l := range excludedLabels {
		if s.HasLabel(l) {
			return false, "label " + l
		}
	}
	// A bead mid-submission: gt done writes the READY TO LAND block with the
	// gt:ready-to-land label (internal/done markReadyToLand), but a read that
	// caught the block and not the label (a lagging read, or a label that went
	// missing) would otherwise sling work the landing worker already owns. The
	// hold reads the block, the half that survives (gt-kr5xv).
	if s.SubmittedForLanding {
		return false, "submitted for landing (live READY TO LAND block in the notes)"
	}
	// The shared hold rule, over the bead's own fields. A decision recorded
	// there — a routing label, gt:needs-human (the old spelling of
	// gt:needs-overseer, which internal/land now writes; excludedLabels never
	// carried it), a hold: label the birds wrote for the overseer to vet, the
	// operator's reservation, or a do-not-redispatch ruling in design or notes
	// — takes the bead off every automatic dispatch path,
	// so the dispatcher must not re-sling it (gt-lxxo4). Reading the rule
	// here is what keeps the dispatcher's draw and the sling guard's the same
	// line.
	// No operator identities are passed: the assignee check above already
	// skipped every assigned bead, so the operator's handle cannot add a hold
	// here. The label and prose arms are unaffected by the setting (gt-ywuip).
	if why := dispatch.DispatchHoldFields(s.Status, s.Labels, s.Assignee, s.Design, s.Notes, nil); why != "" {
		return false, "hold: " + why
	}
	if s.Priority < 0 || s.Priority > maxPriority {
		return false, fmt.Sprintf("priority P%d outside the ceiling P%d", s.Priority, maxPriority)
	}
	return true, ""
}

// stateRefusal is the reason a bead's own status, assignee or kind refuses it,
// or "" when none does. Eligible asks it before the type check, so
// ReportableRefusal asks it too.
func stateRefusal(s Spec) string {
	status := strings.ToLower(strings.TrimSpace(s.Status))
	switch {
	case status == "deferred":
		return "deferred"
	case status != "open":
		return "status " + status
	case strings.TrimSpace(s.Assignee) != "":
		return "assigned to " + s.Assignee
	}
	if why := NotWorkBead(s); why != "" {
		return "not a work bead: " + why
	}
	return ""
}

// ReportableRefusal reports whether Eligible's refusal of s is the board read's
// skip line though s wears no board-carried label: a type the dispatcher does
// not take, or a live READY TO LAND block with no excluded label (gt-jr5elm,
// gt-sm6ds0). A label-held or state-refused bead stays a silent drop.
func ReportableRefusal(s Spec) bool {
	if stateRefusal(s) != "" {
		return false
	}
	if !IsDispatchType(s.Type) {
		return true
	}
	for _, l := range excludedLabels {
		if s.HasLabel(l) {
			return false
		}
	}
	return s.SubmittedForLanding
}

// Order sorts candidates deterministically: priority (P0 first), then
// created_at (oldest first), then id.
func Order(specs []Spec) { OrderWith(specs, nil) }

// OrderWith is Order with each candidate ranked at the better of its own
// priority and the inherited priority eff gives its id (gt-bqdwtb). A candidate
// with no entry in eff keeps its own priority, so a nil map is Order, and a
// spec is never ranked below its own priority.
func OrderWith(specs []Spec, eff map[string]Inherited) {
	rank := func(s Spec) int {
		if e, ok := eff[s.ID]; ok && e.Priority < s.Priority {
			return e.Priority
		}
		return s.Priority
	}
	sort.SliceStable(specs, func(i, j int) bool {
		a, b := specs[i], specs[j]
		if pa, pb := rank(a), rank(b); pa != pb {
			return pa < pb
		}
		ta, tb := parseTime(a.CreatedAt), parseTime(b.CreatedAt)
		if !ta.Equal(tb) {
			// An unparseable time sorts after every parseable one.
			if ta.IsZero() {
				return false
			}
			if tb.IsZero() {
				return true
			}
			return ta.Before(tb)
		}
		return a.ID < b.ID
	})
}

func parseTime(s string) time.Time {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// SeatWindow is a seat's daily closed period: Closed reports whether t falls
// inside it, and OpensAt returns the next instant at or after t when it is
// open. It is the seam the dispatcher reads a window through, so this package
// keeps its clock rule without importing the config package that parses the
// window (gt-t8new).
type SeatWindow interface {
	Closed(t time.Time) bool
	OpensAt(t time.Time) time.Time
}

// Seat is one capped agent the dispatcher may sling onto.
type Seat struct {
	Agent string
	Cap   int // live polecats allowed on this agent
	Live  int // live polecats (and in-flight claims) on this agent
	// InFlight is the part of Live that is slings still running from an earlier
	// dispatch: the roster may not show them yet, and the tick adds each one
	// whose bead no roster seat hooks to Live (specLiveWithInFlight) before
	// ChooseSeat compares it to Cap. Named apart from Live, a seat reading
	// above its cap reads as a double count rather than an admission past the
	// cap (gt-la4r78).
	InFlight int
	// DeadHooked counts how many of Live hold the seat with no tmux session:
	// their polecat crashed and is waiting for a supervised restart. They count
	// toward Cap, and naming them explains a full seat that shows fewer live
	// sessions than its number (gt-tldj4).
	DeadHooked int
	// DeadClasses splits DeadHooked by disposition class (gt-4h6z5c); nil when none is known.
	DeadClasses map[string]int
	// Window is the seat's daily closed period, nil when it never shuts. It is
	// carried rather than snapshotted into a Closed flag: the choice re-reads it
	// against Budget.Now, so a seat whose window shuts between the budget's
	// construction and the choice is seen shut (gt-t8new).
	Window SeatWindow
	// PinnedOnly keeps the seat for beads labeled agent:<Agent>. The random
	// draw for an unlabelled bead passes it over, so a seat opened for one
	// named bead takes no other (gt-zor86).
	PinnedOnly bool
}

// AgentLabelPrefix starts the label that pins a bead to one agent's seats:
// agent:claude-sonnet. An operator or a bead author sets it by hand; a scheduled
// spec entry writes it from its run_agent (gt-tplg6).
const AgentLabelPrefix = "agent:"

// PinnedAgents returns the distinct agent names carried by the bead's agent:
// labels, in label order. One name pins the bead; two or more conflict, and the
// seat choice refuses to guess between them.
func (s Spec) PinnedAgents() []string { return s.labelValues(AgentLabelPrefix) }

// closed reports whether the seat's window holds at t. A zero t is no clock at
// all: the window cannot be read, so the seat counts as shut rather than being
// drawn on a guess. A caller that carries a window must supply Budget.Now, and
// one that does not gets a skip it can see instead of a spawn the window may
// have refused (gt-t8new).
func (s Seat) closed(t time.Time) bool {
	if s.Window == nil {
		return false
	}
	if t.IsZero() {
		return true
	}
	return s.Window.Closed(t)
}

// FreeAt reports whether the seat has room and is open at t. Its window is
// read at t rather than from a snapshot, so a caller asking either side of a
// boundary sees the window shut or open as it is then (gt-t8new).
func (s Seat) FreeAt(t time.Time) bool { return s.Agent != "" && !s.closed(t) && s.Live < s.Cap }

// closedUntil renders when a closed seat opens from t: "closed until 08:00".
// With a zero clock there is no hour to name, so the reason says the window
// cannot be read instead (gt-t8new).
func (s Seat) closedUntil(t time.Time) string {
	if t.IsZero() {
		return "closed, no clock to read the window"
	}
	return "closed until " + s.Window.OpensAt(t).Format("15:04")
}

// takes reports whether the seat may take spec: a bead pinned to an agent (an
// agent:<name> label) is that agent's alone, and a seat of any other agent
// leaves it. A pinned-only seat takes nothing unlabelled, so only its own
// agent's labeled beads reach it.
func (s Seat) takes(spec Spec) bool {
	pinned := spec.PinnedAgents()
	if len(pinned) == 0 {
		return !s.PinnedOnly
	}
	return len(pinned) == 1 && pinned[0] == s.Agent
}

// reason renders the seat for a report: "seat <agent> <live+1>/<cap>".
func (s Seat) reason() string {
	return fmt.Sprintf("seat %s %d/%d", s.Agent, s.Live+1, s.Cap)
}

// Budget is the seat picture the seat choice runs on.
type Budget struct {
	// Seats in the dispatcher's list order. An unlabelled spec draws at random
	// among the free seats that take it; the order decides only which seat an
	// agent named twice keeps.
	Seats []Seat
	// MaxTotal caps live polecats across every seat, where a Seat's Cap caps
	// one agent's. 0 is no total cap (polecat_pool.max_total absent).
	MaxTotal int
	// LiveTotal is the count across every agent. Seats' Live is per agent and
	// a town's live polecats are not all on a seat, so the total is counted
	// from the roster rather than summed from the seats. SetLive fills it, Bump
	// adds to it and Release gives a bump back, so the total moves with the
	// seats.
	LiveTotal int
	// Held names the seats the count holds, one entry per seat counted in Live
	// and LiveTotal, filled from the same seat read. A count above its cap
	// prints them, so an operator can attribute the reading to seats rather
	// than guess which sessions, claims or slings made it (gt-5y87fp).
	Held []HeldSeat
	// NewestSpawn and MinSpawnGap are the stagger: no dispatch while the
	// newest polecat is younger than the gap.
	NewestSpawn time.Time
	MinSpawnGap time.Duration
	// Now is the tick's clock. The seats' windows are read against it at choice
	// time, and the picture and the skip reasons render from it, so a caller
	// that refreshes it before each choice sees a window that shut mid-tick
	// (gt-t8new).
	Now time.Time
	// Rand drives the draw among free seats. Nil draws from the package
	// source; a seeded source makes a test's choice reproducible.
	Rand *rand.Rand
	// charges counts the Bumps still outstanding against each agent, so
	// Release gives back exactly what a bump took and never more. It is
	// per-agent rather than per-seat because Bump charges the total for an
	// agent no seat names too (gt-b5847).
	charges map[string]int
}

// The states a held seat is printed with. They are the words every reader of a
// count above its cap uses — the tick line and the sling refusal — so one seat
// state reads the same everywhere (gt-5y87fp).
const (
	// SeatStateSession is a seat a live polecat session holds.
	SeatStateSession = "session"
	// SeatStateLanding is a seat whose polecat ran gt done and whose bead
	// waits for the landing worker.
	SeatStateLanding = "landing"
	// SeatStateClaim is a seat another sling reserved before its session
	// existed.
	SeatStateClaim = "claim"
	// SeatStateInFlightPrefix starts the state of a seat a running sling holds:
	// "in-flight:<bead>" names the work the sling is for.
	SeatStateInFlightPrefix = "in-flight:"
)

// SeatStateInFlight is the state of a seat a running sling holds for bead.
func SeatStateInFlight(bead string) string { return SeatStateInFlightPrefix + bead }

// HeldSeat is one seat a count holds, named for the reading a count above its
// cap prints.
type HeldSeat struct {
	// Agent is the seat's agent, the count it was tallied under: Picture lists
	// a seat above its cap from the entries naming its agent, so each seat's
	// list sums to the count printed beside it.
	Agent string
	// Name names the seat: "<rig>/<polecat>" for a session, a landing seat or a
	// dead-hooked seat. A claim or a running sling has spawned no polecat, so
	// it names the work it holds the seat for, and a claim that names no bead
	// keeps its own name.
	Name string
	// State is one of the SeatState constants, SeatStateInFlight(bead), or — on
	// a seat a pool reconciliation names — that seat's disposition word (its
	// reuse status or verdict, from the polecat's own state read). Either way it
	// is one word, so a seat prints the same way in every list.
	State string
}

// classWord is the word a sessionless seat's class prints as, where the class
// says who acts: ending clears itself, needs-recovery waits for the overseer
// (gt-2jxns2), awaiting-patrol waits for the patrol to judge it (gt-2wem8f).
// Every other class prints as its own name.
func classWord(class string) string {
	switch class {
	case "ending":
		return "ending (clears itself)"
	case "needs-recovery":
		return "needs the overseer"
	case "awaiting-patrol":
		return "waiting for the patrol to judge it"
	}
	return class
}

// HeldSeatList renders the seats a count holds, "gastown/a:session,
// gastown/b:claim", sorted so a reading is stable. It is empty for no seats,
// and a seat that names nothing still prints its state rather than vanish: the
// list has one entry per seat counted, so it sums to the count printed beside
// it.
func HeldSeatList(seats []HeldSeat) string {
	if len(seats) == 0 {
		return ""
	}
	names := make([]string, 0, len(seats))
	for _, s := range seats {
		names = append(names, s.Name+":"+classWord(s.State))
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// DeadHookedCount names the seats inside a count that no tmux session holds:
// "2 with no session", or "3 with no session (2 working, 1 unread)" with
// classes. It is empty for none; negative or non-summing classes name none
// (gt-4h6z5c). Each class prints as the state reads: a seat whose agent state
// says working prints as working, because a polecat that crashed mid-work
// leaves the same state, so the word claims only what the reading shows
// (gt-gzaica). ending, needs-recovery and awaiting-patrol print as classWord
// says, so the line says who acts on the seat (gt-2jxns2, gt-2wem8f).
func DeadHookedCount(n int, classes map[string]int) string {
	if n == 0 {
		return ""
	}
	word := fmt.Sprintf("%d with no session", n)
	names := make([]string, 0, len(classes))
	sum := 0
	for name, k := range classes {
		if k < 0 {
			return word
		}
		sum += k
		if k > 0 {
			names = append(names, name)
		}
	}
	if sum != n {
		return word
	}
	sort.Slice(names, func(i, j int) bool {
		if a, b := classes[names[i]], classes[names[j]]; a != b {
			return a > b
		}
		return names[i] < names[j]
	})
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = fmt.Sprintf("%d %s", classes[name], classWord(name))
	}
	return word + " (" + strings.Join(parts, ", ") + ")"
}

// SplitLiveDead names a seat's count as its parts: its live sessions, the
// slings still running that the roster may not show yet, and the seats no
// session holds. A seat of 11 with 2 in flight and 1 holding no session reads
// "(8 live + 2 in flight (may double count) + 1 with no session)". total is the
// whole count the dispatcher compares to the cap. The live figure is total less
// the other two terms, and the in-flight term can be counted in live too (see
// Budget.Picture), so the parts are not a partition of total. It is empty when
// no sling is in flight and no seat is missing its session, so a seat carrying
// neither keeps the short wording. A negative count, or in-flight and
// no-session seats together above total, is not a split: it names the counts as
// they are rather than print a negative live figure.
func SplitLiveDead(total, inFlight, dead int, classes map[string]int) string {
	if inFlight == 0 && dead == 0 {
		return ""
	}
	if inFlight < 0 || dead < 0 || inFlight+dead > total {
		return fmt.Sprintf("(counts do not add up: %d in flight, %d with no session, %d counted)", inFlight, dead, total)
	}
	parts := []string{fmt.Sprintf("%d live", total-inFlight-dead)}
	if inFlight > 0 {
		parts = append(parts, fmt.Sprintf("%d in flight (may double count)", inFlight))
	}
	if dead > 0 {
		parts = append(parts, DeadHookedCount(dead, classes))
	}
	return "(" + strings.Join(parts, " + ") + ")"
}

// Picture renders the seats for a report: "claude-sonnet 1/2, ...". A seat's
// count is split into its live sessions, the slings still running and its
// seats with no session, so a full seat that shows fewer live sessions than its
// number says why: "11/9 (8 live + 2 in flight (may double count) + 1 with no session)"
// (gt-tldj4, gt-la4r78). The live figure is the count less the other two terms;
// the count before the cap stays the number the dispatcher decides with. A town
// with a total cap names it too, so the picture a full town is reported with
// holds the cap that held it rather than only the seats under it.
//
// A seat's count, or the town total, above its cap carries
// "(held: <rig>/<polecat>:<state>, ...)": the seats the count was read from,
// named by Held, so the reading can be attributed rather than guessed at. A
// seat above its cap names the entries counted on its agent, so that list sums
// to the count beside it; a town above its total names every entry, summing to
// the total. A reading at or under every cap prints no list and keeps its
// wording (gt-5y87fp). A list sits inside one parenthetical after its count,
// so a reader of the roster still splits the picture into seats.
//
// The live part can count a sling twice. The caller adds each sling still running
// to its agent's count, and the roster shows the same polecat once it spawns, so
// until that sling returns the seat counts it twice. The error is toward fewer
// slings, never more, and the in-flight term is the one that reads the double
// count. A sling the roster already shows as a seat hooking its bead is not
// added, so that seat is not the double count the term names (gt-75fma5).
//
// Budget keeps no reservation across ticks, and none is needed. A sling
// dispatched in an earlier tick is in the daemon's in-flight set from enqueue
// until end, and the tick adds every entry whose bead no roster seat hooks to
// Live (specLiveWithInFlight) before ChooseSeat runs. Bump and Release cover
// only the slings planned in this tick. A reservation here would count the same
// sling a second time.
func (b Budget) Picture() string {
	parts := make([]string, 0, len(b.Seats))
	for _, s := range b.Seats {
		p := fmt.Sprintf("%s %d/%d", s.Agent, s.Live, s.Cap)
		if n := SplitLiveDead(s.Live, s.InFlight, s.DeadHooked, s.DeadClasses); n != "" {
			p += " " + n
		}
		if s.closed(b.Now) {
			p += " (" + s.closedUntil(b.Now) + ")"
		}
		parts = append(parts, p)
	}
	if len(parts) == 0 {
		return "no seats"
	}
	for i, s := range b.Seats {
		if s.Live > s.Cap {
			if held := HeldSeatList(b.heldFor(s.Agent)); held != "" {
				parts[i] += " (held: " + held + ")"
			}
		}
	}
	if b.MaxTotal > 0 {
		total := fmt.Sprintf("total %d/%d", b.LiveTotal, b.MaxTotal)
		if b.LiveTotal > b.MaxTotal {
			if held := HeldSeatList(b.Held); held != "" {
				total += " (held: " + held + ")"
			}
		}
		parts = append(parts, total)
	}
	return strings.Join(parts, ", ")
}

// heldFor returns the entries counted on agent, the seats a seat's own count
// above its cap names. A nil list (no seat on the agent) renders as nothing.
func (b Budget) heldFor(agent string) []HeldSeat {
	var out []HeldSeat
	for _, s := range b.Held {
		if s.Agent == agent {
			out = append(out, s)
		}
	}
	return out
}

// SetHeld names the seats the count holds, from the same seat read the live
// counts came from, so a count above its cap prints one entry per seat counted
// (gt-5y87fp).
func (b *Budget) SetHeld(held []HeldSeat) { b.Held = held }

// SetLive fills each seat's Live from a count per agent, and LiveTotal from the
// whole count: a live polecat on an agent the seats do not name is still a live
// polecat, so a total cap has to see it. It clears InFlight, DeadHooked,
// DeadClasses and Held, the breakdowns of Live, which are set afterwards by
// SetInFlight, SetDeadHooked and SetHeld.
func (b *Budget) SetLive(live map[string]int) {
	total := 0
	b.Held = nil
	for i := range b.Seats {
		b.Seats[i].Live = live[b.Seats[i].Agent]
		b.Seats[i].InFlight = 0
		b.Seats[i].DeadHooked = 0
		b.Seats[i].DeadClasses = nil
	}
	for _, n := range live {
		total += n
	}
	b.LiveTotal = total
}

// SetInFlight fills each seat's in-flight count from a count per agent, after
// SetLive has set Live: the in-flight slings are part of Live, and this names
// the part a reading above the cap can be read against (gt-la4r78).
func (b *Budget) SetInFlight(inFlight map[string]int) {
	for i := range b.Seats {
		b.Seats[i].InFlight = inFlight[b.Seats[i].Agent]
	}
}

// SetDeadHooked fills each seat's dead-hooked count and classes per agent, after
// SetLive has set Live (gt-tldj4, gt-4h6z5c).
func (b *Budget) SetDeadHooked(dead map[string]int, classes map[string]map[string]int) {
	for i := range b.Seats {
		b.Seats[i].DeadHooked = dead[b.Seats[i].Agent]
		b.Seats[i].DeadClasses = classes[b.Seats[i].Agent]
	}
}

// SetDraining adds the polecats the sling's own pool check holds beyond the
// roster: a draining session the roster read as released, which the sling
// still counts because it has no known creation time to release it by. It adds
// each agent's count to the first seat named that agent, as Bump does, and to
// LiveTotal, so the pre-check reads the total the sling refuses on. It runs
// after SetLive, which it does not reset (gt-97ppg).
func (b *Budget) SetDraining(draining map[string]int) {
	for agent, n := range draining {
		if n <= 0 {
			continue
		}
		for i := range b.Seats {
			if b.Seats[i].Agent == agent {
				b.Seats[i].Live += n
				break
			}
		}
		b.LiveTotal += n
	}
}

// Bump records one more polecat on agent, spawned at now. It charges the total
// for every bump, seated or not — an agent no seat names is still a live
// polecat — and records the charge against the agent so Release can give back
// exactly what it took (gt-b5847). The first seat named agent keeps the spawn,
// as the seat list's order decides which of two seats named the same agent a
// polecat occupies.
func (b *Budget) Bump(agent string, now time.Time) {
	for i := range b.Seats {
		if b.Seats[i].Agent == agent {
			b.Seats[i].Live++
			break
		}
	}
	b.LiveTotal++
	if b.charges == nil {
		b.charges = make(map[string]int)
	}
	b.charges[agent]++
	b.NewestSpawn = now
}

// Release gives back one charge Bump recorded for agent for a sling that
// spawned no polecat (gt-9x16z). It gives back only a charge a bump made: a
// release with none behind it leaves the seats and the town total alone, so a
// stray release cannot count the town below what its roster and seats show and
// open room at the total cap that no seat has (gt-b5847).
func (b *Budget) Release(agent string) {
	if b.charges[agent] == 0 {
		return
	}
	b.charges[agent]--
	if b.charges[agent] == 0 {
		delete(b.charges, agent)
	}
	// The seat gives back the spawn Bump put on it; the first seat named agent
	// holds it, as on Bump, so two seats named the same agent move the total
	// once per charge (gt-b5847).
	for i := range b.Seats {
		if b.Seats[i].Agent == agent && b.Seats[i].Live > 0 {
			b.Seats[i].Live--
			break
		}
	}
	if b.LiveTotal > 0 {
		b.LiveTotal--
	}
}

// SeatChoice is the seat decision for one spec.
type SeatChoice struct {
	// Agent is the agent to sling with; empty when Skip.
	Agent string
	// Skip means no seat now; Reason says why. A skip is not a refusal: the
	// bead stays ready and the next tick asks again.
	Skip   bool
	Reason string
}

// ChooseSeat picks a free seat that may take spec within the budget. It never
// exceeds a cap: a seat at its cap is not a seat, and a town at its total is a
// town with no free seat at all. An unlabelled bead draws uniformly among the
// free seats of every model in the mix, so no model is preferred by list
// order; a bead pinned with an agent:<name> label may take only that agent's
// seat. Each seat's window is read against b.Now here, not trusted from a
// snapshot, so a seat that shut since the budget was built is not drawn. A seat
// existing without room for this bead is a skip, not a refusal: the bead stays
// ready and the next tick asks again.
func ChooseSeat(b Budget, spec Spec) SeatChoice {
	// The town's total is asked before the seats are, because it caps every
	// seat at once: a town at its total has no free seat whatever the seats
	// say, and the skip names the cap the operator set rather than a seat's
	// (gt-bcpj5).
	if b.MaxTotal > 0 && b.LiveTotal >= b.MaxTotal {
		return SeatChoice{Skip: true, Reason: fmt.Sprintf("over the town total: %d/%d live polecats across every seat", b.LiveTotal, b.MaxTotal)}
	}
	if b.MinSpawnGap > 0 && !b.NewestSpawn.IsZero() {
		if age := b.Now.Sub(b.NewestSpawn); age < b.MinSpawnGap {
			return SeatChoice{Skip: true, Reason: fmt.Sprintf("min_spawn_gap: newest polecat %s old (< %s)", age.Round(time.Second), b.MinSpawnGap)}
		}
	}
	pinned := spec.PinnedAgents()
	if len(pinned) > 1 {
		return SeatChoice{Skip: true, Reason: fmt.Sprintf("conflicting %s labels (%s): a bead names one agent", AgentLabelPrefix, strings.Join(pinned, ", "))}
	}
	open := make([]Seat, 0, len(b.Seats))
	var passedOver []string
	for _, seat := range b.Seats {
		if !seat.FreeAt(b.Now) {
			continue
		}
		if seat.takes(spec) {
			open = append(open, seat)
		} else {
			passedOver = append(passedOver, seat.Agent)
		}
	}
	if len(open) > 0 {
		seat := open[b.pick(len(open))]
		return SeatChoice{Agent: seat.Agent, Reason: seat.reason()}
	}
	if len(pinned) == 1 {
		// Never another agent's seat: the label says which model may run the
		// bead, so a full or missing seat is a wait, not a fallback.
		left := ""
		if len(passedOver) > 0 {
			left = fmt.Sprintf(" (free seats left alone: %s)", strings.Join(passedOver, ", "))
		}
		for _, seat := range b.Seats {
			if seat.Agent == pinned[0] {
				if seat.closed(b.Now) {
					return SeatChoice{Skip: true, Reason: fmt.Sprintf("waiting for a %s seat, %s%s: %s", pinned[0], seat.closedUntil(b.Now), left, b.Picture())}
				}
				return SeatChoice{Skip: true, Reason: fmt.Sprintf("waiting for a %s seat%s: %s", pinned[0], left, b.Picture())}
			}
		}
		return SeatChoice{Skip: true, Reason: fmt.Sprintf("pinned to %s, which has no seat in the pool%s: %s", pinned[0], left, b.Picture())}
	}
	return SeatChoice{Skip: true, Reason: "seats full: " + b.Picture()}
}

// pick draws an index in [0,n) for the seat choice: the budget's own source
// when it has one, so a test's seed decides the draw, and the package source
// otherwise.
func (b Budget) pick(n int) int {
	if b.Rand != nil {
		return b.Rand.Intn(n)
	}
	return rand.Intn(n)
}

// Contention retry bounds for a dispatch Dolt aborted with Error 1213.
const (
	RetryAttempts   = 4
	RetryBackoffMin = 200 * time.Millisecond
	RetryBackoffMax = 3 * time.Second
)

// IsSerializationFailure reports whether err is a Dolt serialization failure
// (MySQL Error 1213 / SQLSTATE 40001). Only an abort qualifies: Dolt rolls the
// transaction back before reporting it, so repeating the dispatch cannot
// duplicate what the failed attempt wrote.
func IsSerializationFailure(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, marker := range []string{"Error 1213", "serialization failure", "try restarting transaction"} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// RetryOnContention runs fn up to attempts times while it fails with a Dolt
// serialization failure, sleeping a jittered, doubling backoff between tries.
// Any other error, or success, returns at once. It returns the last error and
// the number of attempts made.
func RetryOnContention(attempts int, sleep func(time.Duration), jitter *rand.Rand, fn func() error) (int, error) {
	if attempts < 1 {
		attempts = 1
	}
	var err error
	for attempt := 1; attempt <= attempts; attempt++ {
		err = fn()
		if err == nil || !IsSerializationFailure(err) || attempt == attempts {
			return attempt, err
		}
		sleep(backoff(attempt, jitter))
	}
	return attempts, err
}

func backoff(attempt int, jitter *rand.Rand) time.Duration {
	d := RetryBackoffMin << (attempt - 1)
	if d > RetryBackoffMax || d <= 0 {
		d = RetryBackoffMax
	}
	if jitter != nil {
		// Full jitter over [d/2, d].
		d = d/2 + time.Duration(jitter.Int63n(int64(d/2)+1))
	}
	return d
}

// ErrRetriesExhausted wraps the final contention failure.
var ErrRetriesExhausted = errors.New("dispatch lost to Dolt contention on every attempt")

// FreeSeats is how many polecats the tick may still sling: the open seats'
// cap minus their live count, bounded by max_total when it is set. It is the
// tick's default per-tick limit, so a tick fills the pool rather than a
// fixed number of seats.
func (b Budget) FreeSeats() int {
	free := 0
	for _, s := range b.Seats {
		if s.FreeAt(b.Now) {
			free += s.Cap - s.Live
		}
	}
	if b.MaxTotal > 0 && b.MaxTotal-b.LiveTotal < free {
		free = b.MaxTotal - b.LiveTotal
	}
	if free < 0 {
		return 0
	}
	return free
}
