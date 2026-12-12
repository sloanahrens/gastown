package daemon

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/sandbox"
	"github.com/steveyegge/gastown/internal/sandboxstuck"
	"github.com/steveyegge/gastown/internal/session"
)

// A sling's seat name is its sandbox's name (session.PolecatSessionName), and
// the gateway keeps a sandbox in a terminal failure phase after the seat behind
// it is gone, so the freed name dies again at every session start until the
// sandbox is deleted (gt-zapy97; the release path's own end deletes it,
// gt-wgim24). The guard reads one gateway listing, keeps those names out of the
// dispatcher's draw, and raises the item that names the sandbox to delete.

const (
	// seatSandboxStaleKeyPrefix is the attention item's key prefix; the
	// sandbox's name follows it.
	seatSandboxStaleKeyPrefix = "seat-sandbox-stale:"

	// seatSandboxListTimeout bounds the one gateway call the attention
	// collector makes for the listing, so a gateway that hangs costs its read
	// and not the collectors behind it.
	seatSandboxListTimeout = 30 * time.Second
)

// StaleSeatSandbox is one gateway sandbox in a terminal failure phase.
type StaleSeatSandbox struct {
	// Sandbox is the sandbox's name, which is also its seat's session name:
	// the rig's prefix and the polecat's name.
	Sandbox string
	// Phase is the phase the gateway reports.
	Phase string
	// Since is when the guard first read the sandbox in this phase. It is
	// memory, not state on disk: a daemon restart starts the clock again.
	Since time.Time
}

// Line is the dispatcher's log line for the sandbox: the seat name it keeps out
// of the draw, the phase, the check and runbook that say whether the sandbox
// holds unsaved work, and the command that frees the name after that check.
// The dispatcher logs it once per tick, so a name drawn for three beads does
// not name the same sandbox three times.
func (f StaleSeatSandbox) Line() string {
	return fmt.Sprintf("seat sandbox %s is in phase %s: its seat name is not slung to until the sandbox is deleted; the sandbox may hold unsaved work, so check its seat with gt polecat check-recovery <rig>/<seat> and docs/sandbox-rescue-runbook.md, and delete it only when check-recovery reads clean (%s; if the delete answers \"driver operation is still pending\", follow docs/sandbox-rescue-runbook.md, \"A delete refused as pending\")",
		f.Sandbox, f.Phase, seatSandboxDeleteCommand(f.Sandbox))
}

// seatSandboxDeleteCommand renders the command that deletes the sandbox, with
// the gateway-supplied name as one quoted shell word: a name holding a space, a
// quote or a leading hyphen is passed to openshell as that name, never as a
// second argument or a flag.
func seatSandboxDeleteCommand(sandboxName string) string {
	return "openshell sandbox delete '" + strings.ReplaceAll(sandboxName, "'", `'\''`) + "'"
}

// SeatNameGuard is the dispatcher's answer to which seat names a sling may not
// draw, read from a gateway sandbox listing. A sandbox leaves only by being
// deleted, so a name the guard keeps out stays out until a listing no longer
// has the sandbox.
type SeatNameGuard struct {
	// stale is keyed by sandbox name, so a listing that names a sandbox twice
	// answers once.
	stale map[string]StaleSeatSandbox
	// stuck names the sandboxes sandboxstuck reports as outside Ready for
	// sandboxstuck.After, including phases the failure set does not cover, such
	// as Provisioning. It raises items only: it keeps no name out of the draw,
	// since the phase is the gateway's report and the pod may still run
	// (gt-u9qatj).
	stuck sandboxstuck.Tracker
}

// NewSeatNameGuard returns a guard holding the failing sandboxes of one
// listing, each first seen at now.
func NewSeatNameGuard(entries []sandbox.Entry, now time.Time) *SeatNameGuard {
	g := &SeatNameGuard{}
	g.Observe(entries, now)
	return g
}

// Observe replaces the guard's picture with entries. A sandbox that has left
// the listing is forgotten, so its name can be drawn again once the gateway no
// longer holds it; a sandbox still failing keeps the time it was first seen in
// its current phase.
func (g *SeatNameGuard) Observe(entries []sandbox.Entry, now time.Time) {
	next := make(map[string]StaleSeatSandbox, len(entries))
	for _, e := range entries {
		name := strings.TrimSpace(e.Name)
		phase := strings.TrimSpace(e.Phase)
		if name == "" || !session.SandboxPhaseFailed(phase) {
			continue
		}
		since := now
		if prev, ok := g.stale[name]; ok && strings.EqualFold(prev.Phase, phase) && !prev.Since.After(now) {
			since = prev.Since
		}
		next[name] = StaleSeatSandbox{Sandbox: name, Phase: phase, Since: since}
	}
	g.stale = next
	g.stuck.Observe(sandboxstuckListing(entries), now)
}

// HoldUnrecorded keeps out the name of a sandbox the gateway lists as stopped
// that no seat record names, such as one a gateway restart left stopped with no
// seat behind it (gt-nk5sja). A seat stopped on purpose has a record, so
// recorded tells the two apart. A name Observe already holds is left as it is.
// A record that exists but cannot be read holds its name too, since it is no
// proof of a healthy seat; the read's error comes back wrapped with the name,
// one per held name. A record found, or no recorded at all, holds nothing.
// A new finding is first seen at now: the dispatcher's guard is rebuilt each
// tick and no reader of its findings uses Since; the stale item's age comes
// from the collector's own guard.
func (g *SeatNameGuard) HoldUnrecorded(entries []sandbox.Entry, recorded func(sandbox string) (bool, error), now time.Time) []error {
	if recorded == nil {
		return nil
	}
	var errs []error
	for _, e := range entries {
		name := strings.TrimSpace(e.Name)
		phase := strings.TrimSpace(e.Phase)
		if name == "" || !strings.EqualFold(phase, "stopped") {
			continue
		}
		if _, held := g.stale[name]; held {
			continue
		}
		exists, err := recorded(name)
		if err == nil && exists {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("stale seat record for %s could not be read, holding its name: %w", name, err))
		}
		if g.stale == nil {
			g.stale = make(map[string]StaleSeatSandbox)
		}
		g.stale[name] = StaleSeatSandbox{Sandbox: name, Phase: phase, Since: now}
	}
	return errs
}

// sandboxstuckListing is one gateway listing as the stuck tracker reads it.
func sandboxstuckListing(entries []sandbox.Entry) []sandboxstuck.Sandbox {
	out := make([]sandboxstuck.Sandbox, 0, len(entries))
	for _, e := range entries {
		out = append(out, sandboxstuck.Sandbox{Name: e.Name, Phase: e.Phase, Since: e.Since})
	}
	return out
}

// Findings returns the stale sandboxes, sorted by name.
func (g *SeatNameGuard) Findings() []StaleSeatSandbox {
	out := make([]StaleSeatSandbox, 0, len(g.stale))
	for _, f := range g.stale {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Sandbox < out[j].Sandbox })
	return out
}

// Stale reports the finding for a sandbox by name.
func (g *SeatNameGuard) Stale(sandboxName string) (StaleSeatSandbox, bool) {
	f, ok := g.stale[strings.TrimSpace(sandboxName)]
	return f, ok
}

// Polecats returns the polecat names the stale sandboxes name in the rig with
// rigPrefix, sorted. A sandbox is named for its seat's session
// (session.PolecatSessionName), so the name after the prefix and a hyphen is
// the polecat the pool must not draw. A sandbox named outside the rig's prefix
// names no seat of it and is left alone.
func (g *SeatNameGuard) Polecats(rigPrefix string) []string {
	if rigPrefix == "" {
		return nil
	}
	head := rigPrefix + "-"
	var out []string
	for _, f := range g.Findings() {
		name, ok := strings.CutPrefix(f.Sandbox, head)
		if !ok || name == "" || strings.Contains(name, "/") {
			continue
		}
		out = append(out, name)
	}
	return out
}

// Items is the queue's view: one high item per stale sandbox, keyed
// seat-sandbox-stale:<sandbox>, naming the phase and how long it has been in
// it, and one per sandbox sandboxstuck reports stuck for sandboxstuck.After,
// under the same key prefix. The item clears itself when the sandbox leaves the listing,
// so deleting the sandbox needs no code path here.
func (g *SeatNameGuard) Items(now time.Time) []attention.Item {
	findings := g.Findings()
	out := make([]attention.Item, 0, len(findings))
	for _, f := range findings {
		age := now.Sub(f.Since)
		if age < 0 {
			age = 0
		}
		out = append(out, attention.Item{
			Key:      seatSandboxStaleKeyPrefix + f.Sandbox,
			Kind:     attention.KindSeatSandboxStale,
			Severity: attention.SeverityHigh,
			Summary: fmt.Sprintf("seat sandbox %s has been in phase %s for %s; the spec dispatcher slings to no seat name whose sandbox is stale, so the name stays unusable until the sandbox is deleted: check its seat with gt polecat check-recovery <rig>/<seat> and docs/sandbox-rescue-runbook.md, and delete it only when check-recovery reads clean (%s; if the delete answers \"driver operation is still pending\", follow docs/sandbox-rescue-runbook.md, \"A delete refused as pending\")",
				f.Sandbox, f.Phase, parkedAge(age), seatSandboxDeleteCommand(f.Sandbox)),
		})
	}
	return append(out, g.stuck.Items(now, seatSandboxStaleKeyPrefix)...)
}

// seatSandboxList reads the gateway's sandbox listing; nil is the openshell CLI
// on its active gateway.
type seatSandboxList func(ctx context.Context) ([]sandbox.Entry, error)

// seatSandboxStatus reads one sandbox's status from the gateway the listing
// reads (""), for the stuck item's Ready reason; nil is session.GatewaySandboxPhase.
type seatSandboxStatus func(gateway, name string) (sandbox.Status, error)

// GatewaySandboxListing is the one read of the gateway's sandbox listing the
// dispatcher's sling and the attention collector share, bounded by timeout so
// a gateway that hangs costs the caller the one read and no more. cli is the
// openshell CLI to read, so a test passes one whose Run records the call.
func GatewaySandboxListing(ctx context.Context, cli *sandbox.CLI, timeout time.Duration) ([]sandbox.Entry, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return cli.List(ctx)
}

// gatewaySeatSandboxes is the attention collector's listing, bounded by
// seatSandboxListTimeout.
func gatewaySeatSandboxes(ctx context.Context) ([]sandbox.Entry, error) {
	return GatewaySandboxListing(ctx, &sandbox.CLI{}, seatSandboxListTimeout)
}

// collectStaleSeatSandboxes raises the item of every gateway sandbox in a
// terminal failure phase, and of every sandbox outside Ready for
// sandboxstuck.After, in a town that names a sandbox profile: a town with none
// runs no gateway and is asked nothing. The guard is the daemon's, so a sandbox
// that stays stuck keeps the time it was first read so; a profile or listing
// read that fails returns the error and no items, so the previous tick's items
// are kept rather than cleared by an unanswered read. Each stuck sandbox's item
// then carries the gateway's Ready reason (gt-m7s2wf); a failed-phase sandbox is
// not asked, and a status read that fails leaves the item saying the reason was
// not read rather than failing the collector. The reads are asked one at a time
// and stop once the tick's context is done, so no read is started past the
// tick and the collector waits on at most the one read already in flight.
func (s *attentionSources) collectStaleSeatSandboxes(ctx context.Context) ([]attention.Item, error) {
	profiles, err := s.d.diskMaintenanceSeams().sandboxes()
	if err != nil {
		return nil, fmt.Errorf("reading the town's sandbox profiles: %w", err)
	}
	if len(profiles) == 0 {
		// A town with no sandbox profile runs no gateway, so no seat's
		// sandbox can be stale and the gateway is not asked.
		return nil, nil
	}
	list := s.sandboxList
	if list == nil {
		list = gatewaySeatSandboxes
	}
	entries, err := list(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing gateway sandboxes: %w", err)
	}
	if s.d.seatSandboxGuard == nil {
		s.d.seatSandboxGuard = &SeatNameGuard{}
	}
	guard := s.d.seatSandboxGuard
	guard.Observe(entries, s.now)
	status := s.sandboxStatus
	if status == nil {
		status = session.GatewaySandboxPhase
	}
	return appendStuckSandboxReasons(guard.Items(s.now), func(name string) bool {
		_, failed := guard.Stale(name)
		return failed
	}, func(name string) (sandbox.Status, error) {
		// The seam takes no context, so the tick's deadline is checked before
		// each read: past it the items not yet read say the reason was not read
		// rather than holding the collectors behind this one.
		if err := ctx.Err(); err != nil {
			return sandbox.Status{}, err
		}
		return status("", name)
	}), nil
}

// seatSandboxStaleItem picks the stale-seat items out of the kind's previous
// items, so a failed collector keeps only its own (collectAttention).
func seatSandboxStaleItem(it attention.Item) bool {
	return it.Kind == attention.KindSeatSandboxStale && strings.HasPrefix(it.Key, seatSandboxStaleKeyPrefix)
}
