package daemon

// The image_pin_layers patrol (gt-rhrbyd): once a day it checks every
// digest-pinned image against its registry, so a layer the registry no longer
// serves is found before the next images build. This file is the patrol's
// config key and off-by-default ticker, its last-run record under .runtime, the
// day's check, and the dead-layer record a run leaves behind: only a completed
// check marks the day run.
//
// The ticker is a check cadence, not a run cadence: an in-process ticker resets
// its countdown on every daemon start, so a ticker set to a day would never fire
// in a town that restarts oftener. Due-ness comes from the persisted record, so
// a restart reads the day the town already ran and skips it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/pincheck"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/templates"
)

const (
	// imagePinLayersPatrol is the patrol's name in daemon.patrols and in
	// daemon.container_off.
	imagePinLayersPatrol = "image_pin_layers"

	// imagePinLayersDir is the patrol's directory under the town's .runtime,
	// holding the last-run record.
	imagePinLayersDir = "image-pin-layers"

	// imagePinLayersLastRunFile is the last-run record's name in that
	// directory: the clock reading of the run that last completed, so a tick in
	// the same day runs nothing.
	imagePinLayersLastRunFile = "last-run.json"

	// imagePinLayersFindingsFile is the dead-layer record beside it.
	imagePinLayersFindingsFile = "dead-layers.json"

	// imagePinLayersPlatform is the platform every pin is checked at.
	imagePinLayersPlatform = "linux/arm64"

	// imagePinLayersDeadLayerKey prefixes each pin's dead-layer item.
	imagePinLayersDeadLayerKey = "image-pins-dead-layer"

	// imagePinLayersHubHost is where a pin with no registry host is read.
	imagePinLayersHubHost = "registry-1.docker.io"

	// imagePinLayersCheckTick is how often the patrol asks whether today's run
	// has happened. It is a check, not the run cadence: the record decides
	// whether a tick runs, so a restart catches up within one check and a tick
	// in a day that already ran reads one small file.
	imagePinLayersCheckTick = time.Hour

	// ImagePinLayersInterval is the patrol's cadence: it decides by the UTC day,
	// and the jobs list reads this constant for its row (gt-jm5yhz).
	ImagePinLayersInterval = 24 * time.Hour

	// imagePinLayersTickTimeout bounds a whole run, the registry reads
	// included, so a stuck request frees the patrol's single-flight guard.
	imagePinLayersTickTimeout = 10 * time.Minute

	// imagePinLayersJoinWait bounds how long Run waits for a run still going
	// after the ticker stopped. A run left past it finishes its own bounded
	// reads, and the next start needs nothing it wrote.
	imagePinLayersJoinWait = 10 * time.Second
)

// imagePinLayersDay is the day a run belongs to: the UTC calendar date, so a
// record written by one process and read by the next names the same day
// whenever either starts.
func imagePinLayersDay(at time.Time) string {
	return at.UTC().Format(time.DateOnly)
}

// imagePinLayersLastRunPath returns the path of the last-run record: the
// patrol's own directory under the town's .runtime.
func imagePinLayersLastRunPath(townRoot string) string {
	return filepath.Join(constants.TownRuntimePath(townRoot), imagePinLayersDir, imagePinLayersLastRunFile)
}

// imagePinLayersLastRun is the record's on-disk shape: the clock reading of the
// run that last completed.
type imagePinLayersLastRun struct {
	LastRun time.Time `json:"last_run"`
}

// readImagePinLayersLastRun returns the last completed run's time and whether
// the record names one. A missing record is no run yet rather than an error; a
// record that will not open or parse is an error, and the caller decides what a
// town without a readable record does.
func readImagePinLayersLastRun(path string) (time.Time, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("reading the last-run record %s: %w", path, err)
	}
	var rec imagePinLayersLastRun
	if err := json.Unmarshal(data, &rec); err != nil {
		return time.Time{}, false, fmt.Errorf("parsing the last-run record %s: %w", path, err)
	}
	if rec.LastRun.IsZero() {
		return time.Time{}, false, nil
	}
	return rec.LastRun, true, nil
}

// writeImagePinLayersLastRun records the run that just completed, atomically,
// so a reader sees either the previous record or this one.
func writeImagePinLayersLastRun(path string, at time.Time) error {
	return atomicfile.EnsureDirAndWriteJSON(path, imagePinLayersLastRun{LastRun: at})
}

// imagePinLayersFindingsPath returns the dead-layer record's path.
func imagePinLayersFindingsPath(townRoot string) string {
	return filepath.Join(constants.TownRuntimePath(townRoot), imagePinLayersDir, imagePinLayersFindingsFile)
}

// imagePinLayersFindings is the dead-layer record: the digests a pin's last
// check found unserved, by pin; an empty record is every pin whole.
type imagePinLayersFindings map[string][]string

// readImagePinLayersFindings is the dead-layer record's findings: none when the
// record does not exist yet, and an error when it will not open or parse.
func readImagePinLayersFindings(path string) (imagePinLayersFindings, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return imagePinLayersFindings{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the dead-layer record %s: %w", path, err)
	}
	var f imagePinLayersFindings
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parsing the dead-layer record %s: %w", path, err)
	}
	return f, nil
}

// imagePinLayersObserved is the dead-layer items the record names, keyed by pin.
func imagePinLayersObserved(path string) ([]attention.Item, error) {
	f, err := readImagePinLayersFindings(path)
	if err != nil {
		return nil, err
	}
	items := make([]attention.Item, 0, len(f))
	for ref, dead := range f {
		items = append(items, attention.Item{
			Key:      imagePinLayersDeadLayerKey + ":" + ref,
			Kind:     attention.KindImagePinsDeadLayer,
			Severity: attention.SeverityMedium,
			Summary:  fmt.Sprintf("%s: the registry no longer serves %s", ref, strings.Join(dead, "; ")),
		})
	}
	slices.SortFunc(items, func(a, b attention.Item) int { return strings.Compare(a.Key, b.Key) })
	return items, nil
}

// collectImagePinLayersDeadLayer is the attention queue's read of the dead-layer
// record: no items while the patrol is off, so its items clear.
func (s *attentionSources) collectImagePinLayersDeadLayer(context.Context) ([]attention.Item, error) {
	if s.imagePinLayers == nil {
		return nil, nil
	}
	return s.imagePinLayers()
}

// imagePinLayersRegistryRef is the reference pincheck reads for a pinned image:
// its reader tag dropped and a hostless repository qualified with Docker Hub's.
func imagePinLayersRegistryRef(pinned string) string {
	repo, digest, _ := strings.Cut(pinned, "@")
	if colon := strings.LastIndexByte(repo, ':'); colon > strings.LastIndexByte(repo, '/') {
		repo = repo[:colon]
	}
	host, _, hasRepo := strings.Cut(repo, "/")
	if !hasRepo {
		return imagePinLayersHubHost + "/library/" + repo + "@" + digest
	}
	if host != "localhost" && !strings.ContainsAny(host, ".:") {
		return imagePinLayersHubHost + "/" + repo + "@" + digest
	}
	return repo + "@" + digest
}

// runImagePinLayers is one day's check: every digest-pinned image is asked of
// its registry at linux/arm64 and the dead digests replace the record, so a pin
// found whole clears. A pin the check cannot decide keeps the finding the
// record held for it, because a registry error says nothing about its layers.
// Every pin is checked and the record written before the run fails naming the
// undecided pins, so one pin cannot hide another's dead layer; the failed run
// records no day, and the next start tries again.
func runImagePinLayers(ctx context.Context, recordPath string, pins []string, reg pincheck.Registry) error {
	// An unreadable record counts as no earlier finding: the write below
	// replaces it with this run's findings. The read error is kept so a run
	// that also left a pin undecided says why that pin kept nothing.
	earlier, earlierErr := readImagePinLayersFindings(recordPath)
	if earlierErr != nil {
		earlier = imagePinLayersFindings{}
	}
	findings := imagePinLayersFindings{}
	var undecided []string
	for _, pinned := range pins {
		res, err := pincheck.Check(ctx, reg, imagePinLayersRegistryRef(pinned), []string{imagePinLayersPlatform})
		if err != nil {
			undecided = append(undecided, fmt.Sprintf("%s (%v)", pinned, err))
			if dead := earlier[pinned]; len(dead) > 0 {
				findings[pinned] = dead
			}
			continue
		}
		if len(res.Dead) > 0 {
			findings[pinned] = res.Dead
		}
	}
	if err := atomicfile.EnsureDirAndWriteJSON(recordPath, findings); err != nil {
		return fmt.Errorf("recording the image pin layers findings: %w", err)
	}
	if len(undecided) > 0 {
		msg := fmt.Sprintf("could not decide the layers of %d pin(s): %s", len(undecided), strings.Join(undecided, "; "))
		if earlierErr != nil {
			msg += "; they kept no earlier finding because " + earlierErr.Error()
		}
		return errors.New(msg)
	}
	return nil
}

// imagePinLayersReader is the registry a production run reads every pin
// through: the town's image registry host is read over plain http when its
// Forgejo names http, and every other host over https. It resolves the first
// rig tier_sweep.image_rigs names, the way the daemon's image build record
// reads do, and builds the reader with imageBuildRead. A registry the run
// cannot read is returned with an error and a reader reading every host over
// https, so the caller reports it rather than passing the check off as success.
func imagePinLayersReader(d *Daemon) (pincheck.Registry, error) {
	names, err := d.greenRefImageRigs()
	if err != nil {
		return pincheck.HTTP{}, fmt.Errorf("the town's image registry could not be read: %w", err)
	}
	if len(names) == 0 {
		return pincheck.HTTP{}, errors.New("the town names no image rig to read the image registry from")
	}
	name := names[0]
	fc, err := rig.ResolveForgejoConfigWithError(d.repoFileOpener(), d.config.TownRoot, name)
	if err != nil {
		return pincheck.HTTP{}, fmt.Errorf("the town's image registry could not be read: %w", err)
	}
	if fc == nil || strings.TrimSpace(fc.RemoteURL) == "" {
		return pincheck.HTTP{}, fmt.Errorf("rig %s names no merge_queue.forgejo remote_url, so the town's image registry could not be read", name)
	}
	u, err := url.Parse(strings.TrimSpace(fc.RemoteURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return pincheck.HTTP{}, fmt.Errorf("rig %s's remote_url is not a URL with a scheme and host, so the town's image registry could not be read", name)
	}
	return imageBuildRead(imagevalues.Registry{Scheme: u.Scheme, Host: u.Host}), nil
}

// newImagePinLayersProductionRun is the run a town with no seam installs: it
// reads the town's image registry, checks every pin through it, and reports an
// unreadable registry even when every pin read cleanly, so a check over https
// never passes for a verified town registry. check is the reading half, passed
// in so a test drives the registry the run builds without opening a socket.
func newImagePinLayersProductionRun(townRoot string, d *Daemon, check func(context.Context, string, []string, pincheck.Registry) error) imagePinLayersRunFunc {
	return func(ctx context.Context, _ time.Time) error {
		reader, regErr := imagePinLayersReader(d)
		runErr := check(ctx, imagePinLayersFindingsPath(townRoot), templates.DigestPinnedImages(), reader)
		return errors.Join(regErr, runErr)
	}
}

// imagePinLayersDueDecision is whether this tick is today's run, with the line
// the caller logs either way.
type imagePinLayersDueDecision struct {
	due  bool
	note string
}

// imagePinLayersDue decides whether now falls on a day the town has not run in.
// The record is the day's authority, so a daemon that restarts inside the day
// decides as the one that ran did. A record that cannot be read makes today due
// and says so: a check skipped on a broken record starves the layer check
// silently, while a run only reads the registries again.
func imagePinLayersDue(recordPath string, now time.Time) imagePinLayersDueDecision {
	last, found, err := readImagePinLayersLastRun(recordPath)
	if err != nil {
		return imagePinLayersDueDecision{
			due:  true,
			note: fmt.Sprintf("the last-run record cannot be read (%v), so today's run is due", err),
		}
	}
	if !found {
		return imagePinLayersDueDecision{due: true, note: "no last-run record, so today's run is due"}
	}
	today, lastDay := imagePinLayersDay(now), imagePinLayersDay(last)
	if today == lastDay {
		return imagePinLayersDueDecision{
			note: fmt.Sprintf("already ran on %s (last run %s), so nothing is due", today, last.UTC().Format(time.RFC3339)),
		}
	}
	return imagePinLayersDueDecision{
		due:  true,
		note: fmt.Sprintf("the last run was %s, so %s's run is due", lastDay, today),
	}
}

// imagePinLayersRunFunc is one day's check: the error that ended it, or nil. It
// must return when ctx is done, so the run's bound frees the patrol's
// single-flight guard.
type imagePinLayersRunFunc func(ctx context.Context, at time.Time) error

// startImagePinLayersTicker makes the patrol's own ticker whether or not the
// patrol is on, so a reload that switches it on runs from the next tick; a tick
// while it is off does nothing, since the tick checks isPatrolActive. The run
// seam is installed either way, so that tick has a check to run.
func (d *Daemon) startImagePinLayersTicker() (<-chan time.Time, func()) {
	var ticks <-chan time.Time
	var stop func()
	if newTicker := d.newImagePinLayersTicker; newTicker != nil {
		ticks, stop = newTicker(imagePinLayersCheckTick)
	} else {
		ticks, stop = d.patrolTicker(imagePinLayersPatrol, imagePinLayersCheckTick)
	}
	// A town that installed no run seam gets the production check.
	if d.imagePinLayersRun == nil {
		d.imagePinLayersRun = newImagePinLayersProductionRun(d.config.TownRoot, d, runImagePinLayers)
	}
	if !d.isPatrolActive(imagePinLayersPatrol) {
		return ticks, stop
	}
	d.logger.Printf("Image pin layers ticker started (check interval %v)", imagePinLayersCheckTick)
	// The start check: a one-hour ticker never reaches its first tick in a town
	// that restarts oftener, so the day's check is asked once here, and only when
	// the patrol is on at start. The record decides, so a start inside a day that
	// already ran logs it and runs nothing. A start while gt down holds
	// shutdown.lock runs nothing either, as the ticker case does on every tick.
	if !d.isShutdownInProgress() {
		d.startImagePinLayersTick()
	}
	return ticks, stop
}

// startImagePinLayersTick runs one check on its own goroutine: a due run reads
// every pin from its registry, which does not belong on the main select loop. A
// tick that arrives while the previous one still runs is skipped and logged,
// since two runs at once would read the same registries twice.
func (d *Daemon) startImagePinLayersTick() {
	if d.config == nil || !d.isPatrolActive(imagePinLayersPatrol) {
		return
	}
	if !d.imagePinLayersRunning.CompareAndSwap(false, true) {
		d.logger.Printf("image_pin_layers: previous run still going, skipping")
		return
	}
	d.imagePinLayersCycles.Add(1)
	go func() {
		defer d.imagePinLayersCycles.Done()
		defer d.imagePinLayersRunning.Store(false)
		defer d.recoverPatrolPanic("image_pin_layers")
		d.triggerImagePinLayers()
	}()
}

// triggerImagePinLayers asks the record whether today's run is due and logs what
// it did. A failed run is logged, never recorded as done: the next tick in the
// day runs it again.
func (d *Daemon) triggerImagePinLayers() {
	if d.config == nil || !d.isPatrolActive(imagePinLayersPatrol) {
		return
	}
	ran, note, err := d.runImagePinLayersTick(d.clk().Now())
	if note != "" {
		d.logger.Printf("image_pin_layers: %s", note)
	}
	if err != nil {
		d.logger.Printf("image_pin_layers: %v", err)
		return
	}
	if ran {
		d.logger.Printf("image_pin_layers: today's run completed")
		// The items the record names reach the log, an unreadable record too.
		items, err := imagePinLayersObserved(imagePinLayersFindingsPath(d.config.TownRoot))
		if err != nil {
			d.logger.Printf("image_pin_layers: %v", err)
		}
		for _, it := range items {
			d.logger.Printf("image_pin_layers: %s: %s", it.Key, it.Summary)
		}
	}
}

// runImagePinLayersTick is one tick: it asks whether at falls on a day the town
// has not run in, and calls the run seam only when it does, so a tick inside the
// day reads nothing. A tick with no run seam installed runs nothing and records
// no day, saying so: only a completed check marks the day run, and a day marked
// without one would skip its check for the rest of the day. A run that cannot
// record its day is an error: without the record the next tick reads the day as
// due and runs the check again.
func (d *Daemon) runImagePinLayersTick(at time.Time) (bool, string, error) {
	record := imagePinLayersLastRunPath(d.config.TownRoot)
	decision := imagePinLayersDue(record, at)
	if !decision.due {
		return false, decision.note, nil
	}
	run := d.imagePinLayersRun
	if run == nil {
		return false, fmt.Sprintf("%s, but this build installs no image pin layers check, so nothing ran and no day was recorded", decision.note), nil
	}
	ctx := d.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, imagePinLayersTickTimeout)
	defer cancel()
	if err := run(ctx, at); err != nil {
		return false, decision.note, err
	}
	// The completed check is the patrol's last run for gt jobs, as well as the
	// day record below.
	d.recordPatrolRun(&d.imagePinLayersRecord, imagePinLayersPatrol, at)
	if err := writeImagePinLayersLastRun(record, at); err != nil {
		return true, decision.note, fmt.Errorf("recording the image pin layers run: %w", err)
	}
	return true, decision.note, nil
}

// stopImagePinLayersPatrol stops the patrol's ticker and joins the run it may
// have going, bounded, so Run's return leaves no run reading the town after the
// daemon is gone.
func (d *Daemon) stopImagePinLayersPatrol(stop func()) {
	if stop != nil {
		stop()
	}
	done := make(chan struct{})
	go func() {
		d.imagePinLayersCycles.Wait()
		close(done)
	}()
	newTimer := d.imagePinLayersJoinTimer
	if newTimer == nil {
		newTimer = func(wait time.Duration) (<-chan time.Time, func()) {
			timer := time.NewTimer(wait)
			return timer.C, func() { timer.Stop() }
		}
	}
	bound, stopBound := newTimer(imagePinLayersJoinWait)
	defer stopBound()
	select {
	case <-done:
	case <-bound:
		d.logger.Printf("image_pin_layers: a run is still going %s after the ticker stopped; Run leaves without it", imagePinLayersJoinWait)
	}
}
