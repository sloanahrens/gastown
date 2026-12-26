package doctor

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/doltserver"
)

// EventsJournalCheck warns while any store's config has bd's events journal
// on: nothing wants it on any more (Q135). bd writes a journal only when the
// store's config.yaml turns it on (gt-7iwy0.7). Each store on or off is named
// in the details; only a store whose setting cannot be read fails the check.
// The value is read with any inherited BD_EVENTS_JOURNAL removed.
type EventsJournalCheck struct {
	FixableCheck
	// environ is the environment bd runs under before the check pins it to
	// a store; nil is os.Environ.
	environ func() []string
	// write replaces atomicfile.WriteFile when set, so a test can make the
	// store config write fail.
	write func(path string, data []byte, perm os.FileMode) error
}

// NewEventsJournalCheck creates a new events journal check.
func NewEventsJournalCheck() *EventsJournalCheck {
	return &EventsJournalCheck{
		FixableCheck: FixableCheck{
			BaseCheck: BaseCheck{
				CheckName:        "events-journal",
				CheckDescription: "Warn while any beads store has the events journal on",
				CheckCategory:    CategoryConfig,
			},
		},
	}
}

// Run reads events-journal from hq and every registered rig's store.
func (c *EventsJournalCheck) Run(ctx *CheckContext) *CheckResult {
	rigsConfig, err := config.LoadRigsConfig(filepath.Join(ctx.TownRoot, "mayor", "rigs.json"))
	if err != nil {
		return &CheckResult{
			Name:    c.Name(),
			Status:  StatusError,
			Message: "Could not load rigs registry",
			Details: []string{err.Error()},
		}
	}
	stores := []string{"hq"}
	rigs := make([]string, 0, len(rigsConfig.Rigs))
	for name := range rigsConfig.Rigs {
		rigs = append(rigs, name)
	}
	sort.Strings(rigs)
	stores = append(stores, rigs...)

	env := os.Environ
	if c.environ != nil {
		env = c.environ
	}

	var on, off, unreadable, details []string
	checked := 0
	for _, name := range stores {
		dir := doltserver.FindRigBeadsDir(ctx.TownRoot, name)
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		checked++
		v, err := ctx.bd(filepath.Dir(dir), beads.EventsJournalProbeEnv(env(), dir)).ConfigGet(beads.EventsJournalKey)
		configPath := filepath.Join(dir, "config.yaml")
		switch {
		case err != nil:
			unreadable = append(unreadable, name)
			details = append(details, fmt.Sprintf("%s: cannot read %s: %s", name, beads.EventsJournalKey, bdOutput(err)))
		case beads.EventsJournalOn(v):
			on = append(on, name)
			details = append(details, fmt.Sprintf("%s: %s is on in %s", name, beads.EventsJournalKey, configPath))
		case strings.TrimSpace(v) == "":
			off = append(off, name)
			details = append(details, fmt.Sprintf("%s: %s is not set in %s; bd's default is off", name, beads.EventsJournalKey, configPath))
		default:
			off = append(off, name)
			details = append(details, fmt.Sprintf("%s: %s is off in %s", name, beads.EventsJournalKey, configPath))
		}
	}

	if len(unreadable) > 0 {
		return &CheckResult{
			Name:    c.Name(),
			Status:  StatusError,
			Message: fmt.Sprintf("Cannot read the %s setting in %d store(s)", beads.EventsJournalKey, len(unreadable)),
			Details: details,
		}
	}
	status := StatusOK
	if len(on) > 0 {
		status = StatusWarning
	}
	result := &CheckResult{
		Name:    c.Name(),
		Status:  status,
		Message: fmt.Sprintf("Events journal on in %d of %d store(s)", len(on), checked),
		Details: details,
	}
	if len(on) > 0 {
		result.FixHint = "Run 'gt doctor fix events-journal' to switch it off in the store config"
	}
	return result
}

// Fix switches the events journal off in each store whose setting is on by
// rewriting the top-level events-journal line of the store's own config.yaml to
// "events-journal: false". It never calls ConfigSet and leaves an off or unset
// store's file alone. Every store is tried; errors are joined, each naming its
// store.
func (c *EventsJournalCheck) Fix(ctx *CheckContext) error {
	rigsConfig, err := config.LoadRigsConfig(filepath.Join(ctx.TownRoot, "mayor", "rigs.json"))
	if err != nil {
		return fmt.Errorf("could not load rigs registry: %w", err)
	}
	rigs := make([]string, 0, len(rigsConfig.Rigs))
	for name := range rigsConfig.Rigs {
		rigs = append(rigs, name)
	}
	sort.Strings(rigs)
	stores := append([]string{"hq"}, rigs...)
	env := os.Environ
	if c.environ != nil {
		env = c.environ
	}
	write := c.write
	if write == nil {
		write = atomicfile.WriteFile
	}

	var errs []error
	for _, name := range stores {
		dir := doltserver.FindRigBeadsDir(ctx.TownRoot, name)
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		v, err := ctx.bd(filepath.Dir(dir), beads.EventsJournalProbeEnv(env(), dir)).ConfigGet(beads.EventsJournalKey)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: cannot read %s: %s", name, beads.EventsJournalKey, bdCause(err)))
			continue
		}
		if !beads.EventsJournalOn(v) {
			continue
		}
		if err := turnOffEventsJournal(filepath.Join(dir, "config.yaml"), name, write); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// turnOffEventsJournal rewrites the top-level events-journal line whose value
// beads.EventsJournalOn accepts in path to "events-journal: false". Every other
// byte and the file's mode stay. A file with no such line is refused untouched.
func turnOffEventsJournal(path, store string, write func(string, []byte, os.FileMode) error) error {
	info, statErr := os.Stat(path)
	data, readErr := os.ReadFile(path)
	if err := errors.Join(statErr, readErr); err != nil {
		return fmt.Errorf("%s: cannot read %s: %w", store, path, err)
	}
	lines := strings.SplitAfter(string(data), "\n")
	replaced := false
	for i, line := range lines {
		body := strings.TrimRight(line, "\r\n")
		rest, ok := strings.CutPrefix(body, beads.EventsJournalKey+":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 || !beads.EventsJournalOn(strings.Trim(fields[0], `"'`)) {
			continue
		}
		lines[i] = beads.EventsJournalKey + ": false" + line[len(body):]
		replaced = true
		break
	}
	if !replaced {
		return fmt.Errorf("%s: no top-level %s on line in %s (the value comes from elsewhere)", store, beads.EventsJournalKey, path)
	}
	if err := write(path, []byte(strings.Join(lines, "")), info.Mode().Perm()); err != nil {
		return fmt.Errorf("%s: cannot write %s: %w", store, path, err)
	}
	return nil
}
