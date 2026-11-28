package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landworker"
)

// reviewPoolEnv is the environment wireReviewPool reads om's config location
// through: os.LookupEnv, os.UserHomeDir and os.Stat in production, and injected
// fakes in the tests (gt-aovgi3, gt-lfykjq).
type reviewPoolEnv struct {
	// lookup reads an environment variable; nil is os.LookupEnv.
	lookup func(key string) (string, bool)
	// home returns the user's home directory; nil is os.UserHomeDir. Its
	// result is needed only when XDG_CONFIG_HOME names no directory.
	home func() (string, error)
	// stat reports om's config file; nil is os.Stat. An error means the review
	// key's config file cannot be used (gt-lfykjq).
	stat func(name string) (os.FileInfo, error)
	// sweep removes the review-* directories a daemon that died mid-review left
	// under the work root; nil is land.SweepReviewDirs, called with a git handle
	// on the Lander's repo so a unit test injects a fake and runs no git (gt-vwrg30).
	sweep func(workRoot string, g land.Repo) error
	// sweepLedger, when non-nil, admits each work root once per process, so a
	// rebuilt rig worker does not sweep again; nil admits every call (the
	// wiring test's seam) (gt-vwrg30).
	sweepLedger *sync.Map
}

// reviewPoolSweeps admits each rig work root once per daemon process: a
// rebuild (the patrol re-enabled) must not sweep again (gt-vwrg30). Entries
// never expire, but a work root is a rig's directory for the process's life.
var reviewPoolSweeps sync.Map

// wireReviewPool is where the daemon wires the review pool into a rig's
// landing worker. The pool is per-rig and off by default: a rig the config
// does not list leaves the Lander and the Worker exactly as they were, because
// the pool may only add a queue-time review and never change how a landing
// runs (gt-eduozs). When the pool is on for the rig, the Lander is given the
// rig's review-ahead store and the path of om's own config file, so a landing
// can reuse a review its queue-time twin made (gt-yqoha0, gt-aovgi3); it sets
// no reuse window, because a stored verdict is refused only when something it
// was judged on moves (gt-jzke8q). The Worker is given that store, its Prune
// and the pool that fills it (gt-sywmws, gt-vlecqo), and the leftover review
// directories of a daemon that died mid-review are swept first (gt-vwrg30).
//
// The error is the on path's when om's config file cannot be named or does not
// exist: the wiring is undone and the pool stays off, so a failure never reads
// as a wired pool (gt-aovgi3, gt-lfykjq). wireRigReviewPool, the production
// entry point, logs that error; this function only returns it (gt-lmflya).
func (d *Daemon) wireReviewPool(rig string, cfg *config.LandingWorkerConfig, l *land.Lander, w *landworker.Worker, workRoot string, env reviewPoolEnv) error {
	on, max, err := cfg.ReviewPoolFor(rig)
	if err != nil {
		// A bad review_pool block fails loud and leaves the pool off: the rig
		// keeps landing without one until the config is fixed, because the next
		// worker construction rereads the config and this function never retries
		// (gt-eduozs).
		d.logger.Printf("landing_worker: %s: review pool off: %v", rig, err)
		return nil
	}
	if !on {
		return nil
	}
	// The store hangs off the town the Lander already lands for, so its
	// records sit beside the town's other landing state (gt-yqoha0).
	l.Ahead = land.TownAheadStore(l.TownRoot, rig)
	// The review key is computed from om's own config file, so a pool wired
	// without it could never produce a verdict the landing could trust: a
	// missing config file or a path this function cannot name undoes the
	// wiring above rather than leaving the pool on (gt-lfykjq).
	stat := env.stat
	if stat == nil {
		stat = os.Stat
	}
	omPath, err := reviewPoolOMConfigPath(env)
	if err == nil {
		if _, statErr := stat(omPath); statErr != nil {
			err = fmt.Errorf("om config: %w", statErr)
		}
	}
	if err != nil {
		l.Ahead, l.OMConfigPath = nil, ""
		return fmt.Errorf("landing_worker: %s: review pool off: %w", rig, err)
	}
	l.OMConfigPath = omPath
	// A daemon that died mid-review left its review-* directories under the
	// work root, and no live review owns them, so they are swept on this rig
	// worker's construction (the daemon's boot for the rig) through a git
	// handle on the Lander's repo with hooks off (gt-vwrg30, gt-sqy9ss). The
	// ledger keeps that once per work root: a rebuilt worker must not remove a
	// live review's directory. A failed sweep is clutter: log it, wire on.
	sweepDue := true
	if env.sweepLedger != nil {
		_, already := env.sweepLedger.LoadOrStore(workRoot, struct{}{})
		sweepDue = !already
	}
	if sweepDue {
		sweep := env.sweep
		if sweep == nil {
			sweep = land.SweepReviewDirs
		}
		if err := sweep(workRoot, land.CommittingGit(l.Repo).WithoutAllHooks()); err != nil {
			d.logger.Printf("landing_worker: %s: review pool: sweep leftover review directories: %v", rig, err)
		}
	}
	// The Worker gets the pool that fills the store and the store itself as its
	// hints, so a review that finishes while the bead queues is the verdict its
	// landing finds. Its lines go to the log the landing writes to (gt-sywmws).
	// It also gets the store's Prune, run once on its first successful ready
	// list to drop records of beads that are not awaiting landing (gt-vlecqo).
	// Begin is the daemon's landing-pass gate, so an ahead review counts as a
	// landing pass: while a hold or drain is on Begin answers false and the pool
	// starts nothing. End gives back the slot that a true Begin took, once per
	// review, so the in-flight count returns to zero when the pool is idle
	// (gt-zajcg2).
	w.Stored = l.Ahead
	w.PruneStored = l.Ahead.Prune
	w.Pool = &landworker.ReviewPool{
		Reviewer: l,
		Hints:    l.Ahead,
		Max:      max,
		Begin:    d.beginLandingPass,
		End:      d.landingPassEnded,
		Logf:     w.Logf,
	}
	return nil
}

// wireRigReviewPool is the production entry point for the review pool: it wires
// a rig's landing worker with the environment held on the Daemon, whose zero
// value reads this process's environment, so a unit test can point om's config
// at its own file (gt-lmflya). The one sweep ledger is supplied here, for the
// real sweep only: a test's injected sweep is the test's to call, so its rows
// stay independent of one another (gt-vwrg30). wireReviewPool leaves the pool
// off when it returns an error; the wiring does not fail the worker's
// construction, so the error is logged here, once (gt-m0s4td).
func (d *Daemon) wireRigReviewPool(rig string, cfg *config.LandingWorkerConfig, l *land.Lander, w *landworker.Worker, workRoot string) {
	// The environment is copied before the ledger is added; the Daemon's field
	// is never written, so concurrent rig constructions do not race on it.
	env := d.reviewPoolEnv
	if env.sweep == nil && env.sweepLedger == nil {
		env.sweepLedger = &reviewPoolSweeps
	}
	if err := d.wireReviewPool(rig, cfg, l, w, workRoot, env); err != nil {
		d.logger.Print(err)
	}
}

// reviewPoolOMConfigPath resolves om's config file the way om does
// (gt-3fr65j): $XDG_CONFIG_HOME/om/config.json when that variable names a
// directory, else <home>/.config/om/config.json. A home directory the process
// cannot name is not fatal when XDG_CONFIG_HOME already names the file, and is
// reported as the cause when the fallback needed it (gt-aovgi3).
func reviewPoolOMConfigPath(env reviewPoolEnv) (string, error) {
	lookup, homeFn := env.lookup, env.home
	if lookup == nil {
		lookup = os.LookupEnv
	}
	if homeFn == nil {
		homeFn = os.UserHomeDir
	}
	home, homeErr := homeFn()
	path, err := omConfigPath(lookup, home)
	if err != nil {
		if homeErr != nil {
			return "", fmt.Errorf("om config: read the home directory: %w", homeErr)
		}
		return "", err
	}
	return path, nil
}

// omConfigPath returns om's config file as om resolves it in its own
// internal/config/config.go: $XDG_CONFIG_HOME/om/config.json when
// XDG_CONFIG_HOME holds a non-empty value, else <home>/.config/om/config.json.
// An empty home with no XDG value is an error, because the fallback then names
// no directory. os.UserConfigDir is not this rule on macOS. No file is read
// here (gt-3fr65j).
func omConfigPath(lookup func(string) (string, bool), home string) (string, error) {
	if dir, ok := lookup("XDG_CONFIG_HOME"); ok && dir != "" {
		return filepath.Join(dir, "om", "config.json"), nil
	}
	if home == "" {
		return "", errors.New("om config: no non-empty XDG_CONFIG_HOME and no home directory")
	}
	return filepath.Join(home, ".config", "om", "config.json"), nil
}
