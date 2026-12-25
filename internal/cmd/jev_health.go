package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/jev"
	"github.com/steveyegge/gastown/internal/jev/health"
)

// jevStatFunc is the stat the copy read uses. The commands pass os.Stat; a test
// passes one that fails on a path, since no real path fails the copy alone.
type jevStatFunc func(name string) (fs.FileInfo, error)

// jevCopyWrite is the newest write of the Jev log copy a command read: when the
// file was last written and which file, so a --json reader can tell which copy
// produced the numbers beside it.
type jevCopyWrite struct {
	At   *time.Time `json:"at"`
	Path string     `json:"path,omitempty"`
}

// jevLogCopy is the newest write among the files of the copy a command read:
// the enabled batteries' logs and the usage ledger, or the one log a scorecard
// read.
type jevLogCopy struct {
	Newest *time.Time
	Path   string
}

// jevCopyNote is what a command reports about its copy beside its own output:
// the line above its table and the --json fields that carry the same verdict.
// Warning names why the copy could not be read, and is empty when it was.
type jevCopyNote struct {
	Line    string
	Doc     *jevCopyWrite
	Stale   bool
	Warning string
}

// doc is the copy's --json form, nil when no file of the copy has been written.
func (c jevLogCopy) doc() *jevCopyWrite {
	if c.Newest == nil {
		return nil
	}
	return &jevCopyWrite{At: c.Newest, Path: c.Path}
}

// observe folds one file's write into the copy. A file that does not exist is a
// battery that never wrote; any other failure stops the read, so a copy it could
// not measure never reads as a quiet one.
func (c *jevLogCopy) observe(stat jevStatFunc, path string) error {
	info, err := stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	// A directory's mtime says nothing about what the daemon wrote, so a log
	// path that is not a file is refused rather than measured.
	if !info.Mode().IsRegular() {
		return fmt.Errorf("reading %s: not a regular file", path)
	}
	if at := info.ModTime(); c.Newest == nil || at.After(*c.Newest) {
		c.Newest, c.Path = &at, path
	}
	return nil
}

// jevReadCopy finds the newest write in the copy: the logs of the batteries cfg
// enables and the usage ledger, or only the one log a command read when only is
// set. A disabled battery's log is not the daemon's live copy, so it is left out.
func jevReadCopy(townRoot string, cfg health.Config, stat jevStatFunc, only string) (jevLogCopy, error) {
	if only != "" {
		c := jevLogCopy{Path: only}
		if err := c.observe(stat, only); err != nil {
			return jevLogCopy{}, err
		}
		return c, nil
	}
	var newest jevLogCopy
	for _, b := range health.Batteries {
		if !cfg.Enabled[b.ConfigKey] {
			continue
		}
		if err := newest.observe(stat, b.LogPath(townRoot)); err != nil {
			return jevLogCopy{}, err
		}
	}
	if err := newest.observe(stat, jev.UsageLedgerPath(townRoot)); err != nil {
		return jevLogCopy{}, err
	}
	return newest, nil
}

// jevCopyAge reads the copy a Jev command prints beside its output and judges how
// old it is at now. The copy is jevReadCopy's: the enabled batteries' logs and
// the ledger, or the one log only when a command reads just that file. It never
// returns an error. A patrol config or a file that cannot be read becomes the
// warning, and the copy is not called fresh; the command still prints its normal
// output beside it.
func jevCopyAge(townRoot string, now time.Time, stat jevStatFunc, only string) jevCopyNote {
	cfg, err := daemon.ReadPatrolConfig(townRoot)
	if err != nil {
		return jevCopyUnread(fmt.Sprintf("reading the patrol config: %v", err))
	}
	cfgOut := jevHealthConfig(cfg)
	c, err := jevReadCopy(townRoot, cfgOut, stat, only)
	if err != nil {
		return jevCopyUnread(err.Error())
	}
	line, stale := jevLogCopyText(c, now)
	return jevCopyNote{Line: line, Doc: c.doc(), Stale: stale}
}

// jevCopyUnread is the note for a copy that could not be read: the line warns
// with the reason, the --json fields carry it as copy_warning, and the copy is
// not called fresh.
func jevCopyUnread(reason string) jevCopyNote {
	return jevCopyNote{
		Line:    "log copy: WARNING: cannot be read: " + reason,
		Stale:   true,
		Warning: reason,
	}
}

// jevLogCopyText renders the line a command prints above its output, and reports
// whether it is the warning form: the copy has no write yet.
func jevLogCopyText(c jevLogCopy, now time.Time) (line string, stale bool) {
	if c.Newest == nil {
		return jevCopyWarningLine("no file of the copy has been written"), true
	}
	age := now.Sub(*c.Newest)
	if age < 0 {
		// A write stamped ahead of the clock is still a write; only how long
		// ago it was written is unknown.
		age = 0
	}
	body := fmt.Sprintf("newest write %s (%s ago) at %s", jevCopyStamp(*c.Newest), jevAgeText(age), c.Path)
	return "log copy: " + body, false
}

// jevCopyWarningLine is the warning form of the copy line, naming why the copy
// may not be the one the daemon writes.
func jevCopyWarningLine(reason string) string {
	return "log copy: WARNING: " + reason + " — this copy may not be the one the daemon writes"
}

// jevCopyStamp prints a write time in UTC, the format the copy line prints
// times in.
func jevCopyStamp(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04Z")
}

// jevAgeText prints how long ago a write landed at the coarsest unit that still
// says something.
func jevAgeText(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
}

// jevHealthConfig reads whether the town turned on each battery's patrol. Every
// jev_* key is opt-in in daemon.IsPatrolEnabled, so an unset key reads off
// there and nowhere else.
func jevHealthConfig(cfg *daemon.DaemonPatrolConfig) health.Config {
	out := health.Config{
		Enabled: make(map[string]bool, len(health.Batteries)),
	}
	for _, b := range health.Batteries {
		out.Enabled[b.ConfigKey] = daemon.IsPatrolEnabled(cfg, b.ConfigKey)
	}
	return out
}
