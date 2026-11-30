package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"time"
)

// The Mango panel: the town-metrics report on which predictors of a landing
// outcome replicated on the holdout. panel.json comes from a Python process
// outside the dashboard, so the reader trusts nothing in it: every string is
// stripped and capped before it reaches the page, a file the reader cannot make
// sense of is a named error rather than a guess, and the read opens the file for
// reading only and writes nothing.

const (
	mangoPanelFile = "panel.json"

	// mangoSchema is the panel shape this reader knows. A file naming another
	// version is an error state: its fields are not this panel's to guess at.
	mangoSchema = 1

	// mangoPanelMaxBytes refuses a larger panel before reading it, so a file
	// that is not one of the writer's cannot be read into memory to be
	// rejected. The writer's own panels run a few kilobytes.
	mangoPanelMaxBytes = 256 << 10

	// mangoStale is the age past which the panel reads as stale. The analysis
	// is rebuilt daily, so this leaves a day of missed rebuilds before the page
	// calls the panel old.
	mangoStale = 36 * time.Hour

	// The caps on the panel's lists, in entries. The writer trims each list to
	// the same count; the reader trims again because a panel from another hand
	// is not the writer's, and a row taller than the page has room for. A dated
	// list reads oldest first, so its cap keeps the newest entries.
	mangoWeeklyMax = 26
	mangoEventsMax = 16

	// mangoEstimateBandsMax caps the estimate profile at the writer's five
	// bands, narrowest first. A band past the cap is not one the analysis
	// measured, so the page draws the first five and no more.
	mangoEstimateBandsMax = 5

	// mangoFreeTextMax caps an event's what and an estimate band's name, the
	// strings the page draws whose length the writer does not bound, in runes.
	mangoFreeTextMax = 120

	// mangoDayLayout is the writer's date format for a week and an event: a
	// calendar day with no time of day.
	mangoDayLayout = "2006-01-02"
)

// Mango states. Fresh and stale are a panel generated within mangoStale of the
// read or older, missing is a panel the writer has not produced yet, and error
// is one the reader could not use, named in Mango.Note.
const (
	MangoFresh   = "fresh"
	MangoStale   = "stale"
	MangoMissing = "missing"
	MangoError   = "error"
)

// mangoNoPanel is the sentence the panel carries before its first collection.
const mangoNoPanel = "not collected yet"

// mangoNoPanelRead is the sentence for a reader that hands the hub no panel at
// all, which is a state the reader did not name itself.
const mangoNoPanelRead = "the panel reader returned no panel"

// mangoOversize names the size cap the way the page shows it. The number is
// read out of the cap itself, so the sentence and the reader that enforces it
// cannot come apart.
var mangoOversize = fmt.Sprintf("the panel is larger than %d KiB", mangoPanelMaxBytes>>10)

var errMangoOversize = errors.New("mango: panel over the size cap")

// mangoPanel is the shape of the file the writer produces. The key names are
// the writer's own: a panel from another shape is this reader's error state,
// not a set of fields to rename here. A panel that still carries a `targets`
// list has no field for it, so the decoder drops the key.
type mangoPanel struct {
	SchemaVersion int          `json:"schema_version"`
	GeneratedAt   string       `json:"generated_at"`
	Items         int          `json:"items"`
	SnapshotHours int          `json:"snapshot_hours"`
	Weekly        []mangoWeek  `json:"weekly"`
	Events        []mangoEvent `json:"events"`
	EraMarks      []mangoEvent `json:"era_marks"`
	EstimateBands []mangoBand  `json:"estimate_bands"`
}

// mangoWeek is one week of the panel's trend as the file writes it: the landings
// that week across every rig and the share of them rejected before landing.
// Partial marks a week whose seven days were not over at the analysis's now, so
// the page draws its share as still moving; the writer leaves the key out when
// the week is complete.
type mangoWeek struct {
	Week          string  `json:"week"`
	Landings      int     `json:"landings"`
	RejectedShare float64 `json:"rejected_share"`
	Partial       bool    `json:"partial"`
}

// mangoBand is one estimate band as the file writes it: the band's name, the
// landings it took, the shares of them rejected before landing and reaching the
// overrun stop, and whether its landings are too few for the shares to read.
type mangoBand struct {
	Band          string  `json:"band"`
	Landings      int     `json:"landings"`
	RejectedShare float64 `json:"rejected_share"`
	OverrunShare  float64 `json:"overrun_share"`
	Thin          bool    `json:"thin"`
}

// mangoEvent is one regime event the trend is marked with, as the file writes
// it: the day the regime changed and what changed.
type mangoEvent struct {
	Date string `json:"date"`
	What string `json:"what"`
}

// MangoWeek is one week of the panel's trend: the landings that week and the
// share of them rejected before landing. Partial marks a week whose seven days
// are not over, whose share is still moving; it is absent when the week is
// complete.
type MangoWeek struct {
	Week          string  `json:"week"`
	Landings      int     `json:"landings"`
	RejectedShare float64 `json:"rejected_share"`
	Partial       bool    `json:"partial,omitempty"`
}

// MangoBand is one estimate band as the page draws it: the band's name, the
// landings it took, the shares of them rejected before landing and reaching the
// overrun stop, and whether its landings are thin.
type MangoBand struct {
	Band          string  `json:"band"`
	Landings      int     `json:"landings"`
	RejectedShare float64 `json:"rejected_share"`
	OverrunShare  float64 `json:"overrun_share"`
	Thin          bool    `json:"thin,omitempty"`
}

// MangoEvent is one regime change the trend is marked with: the day and what
// changed.
type MangoEvent struct {
	Date string `json:"date"`
	What string `json:"what"`
}

// Mango is the town-metrics panel as the page draws it: when the analysis ran,
// whether that is stale, the landings and snapshot hours it covered, and the
// trend and estimate profile it measured.
type Mango struct {
	At    time.Time `json:"at"`
	State string    `json:"state"` // fresh, stale, missing, error
	// Note names the state in the panel's header: "fresh", "stale", the error
	// that stopped the read, or why there is no panel to read.
	Note string `json:"note,omitempty"`
	// GeneratedAt is when the writer built the panel, absent until one is read.
	GeneratedAt *time.Time `json:"generated_at,omitempty"`
	// Items and SnapshotHours are what the analysis covered: landings and the
	// hours of snapshots joined to them.
	Items         int `json:"items"`
	SnapshotHours int `json:"snapshot_hours"`
	// Weekly is the rejected-share trend, oldest first, and Events the regime
	// changes drawn against it. EraMarks is the trend's runtime-era marks,
	// oldest first. All three are empty lists, never null, on a panel that
	// carried none.
	Weekly   []MangoWeek  `json:"weekly"`
	Events   []MangoEvent `json:"events"`
	EraMarks []MangoEvent `json:"era_marks"`
	// EstimateBands is the estimate profile, narrowest band first. It is an
	// empty list, never null, on a panel that carried none.
	EstimateBands []MangoBand `json:"estimate_bands"`
}

// ReadMango returns the town-metrics panel in dir as it stands at now. A panel
// that is not there reads as missing, one the reader cannot use as error, and
// one generated more than mangoStale before now as stale.
func ReadMango(dir string, now time.Time) *Mango {
	m := &Mango{
		At:            now,
		Weekly:        []MangoWeek{},
		Events:        []MangoEvent{},
		EraMarks:      []MangoEvent{},
		EstimateBands: []MangoBand{},
	}
	raw, err := readRegularCloudFile(filepath.Join(dir, mangoPanelFile), mangoPanelMaxBytes, errMangoOversize)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		m.State, m.Note = MangoMissing, mangoNoPanel
		return m
	case errors.Is(err, errMangoOversize):
		m.State, m.Note = MangoError, mangoOversize
		return m
	case err != nil:
		m.State, m.Note = MangoError, "the panel could not be read"
		return m
	}
	var p mangoPanel
	if err := json.Unmarshal(raw, &p); err != nil {
		m.State, m.Note = MangoError, "the panel is not valid JSON"
		return m
	}
	if p.SchemaVersion != mangoSchema {
		m.State, m.Note = MangoError, fmt.Sprintf("unknown schema version %d", p.SchemaVersion)
		return m
	}
	gen, err := time.Parse(time.RFC3339, strings.TrimSpace(p.GeneratedAt))
	if err != nil {
		m.State, m.Note = MangoError, "the panel has no generated_at timestamp"
		return m
	}
	m.GeneratedAt = &gen
	m.Items, m.SnapshotHours = p.Items, p.SnapshotHours
	m.Weekly, m.Events = mangoWeeks(p.Weekly), mangoEvents(p.Events)
	m.EraMarks = mangoEvents(p.EraMarks)
	m.EstimateBands = mangoEstimateBands(p.EstimateBands)
	m.State, m.Note = mangoFreshness(gen, now)
	return m
}

// mangoFreshness names a panel the reader could use by its generation time: fresh
// until it is mangoStale old, stale after. The hub stamps its snapshots by this
// same rule, so the badge a page draws cannot disagree with the age beside it.
func mangoFreshness(gen, now time.Time) (state, note string) {
	if now.Sub(gen) > mangoStale {
		return MangoStale, "stale"
	}
	return MangoFresh, "fresh"
}

// mangoFraction reports whether v is a proportion. NaN fails both comparisons,
// so a value JSON cannot have carried but Go can is dropped too.
func mangoFraction(v float64) bool {
	return v >= 0 && v <= 1
}

// mangoWeeks builds the page's trend from the panel's: a row whose week is not a
// calendar day, whose landings are negative or whose share is not a proportion
// is dropped, and the rest keep the writer's oldest-first order and its partial
// flag. A list over the cap keeps its newest weeks, since the newest is the end
// of the trend the page draws.
func mangoWeeks(in []mangoWeek) []MangoWeek {
	out := make([]MangoWeek, 0, len(in))
	for _, w := range in {
		if !mangoDay(w.Week) || w.Landings < 0 || !mangoFraction(w.RejectedShare) {
			continue
		}
		out = append(out, MangoWeek{
			Week:          w.Week,
			Landings:      w.Landings,
			RejectedShare: w.RejectedShare,
			Partial:       w.Partial,
		})
	}
	if len(out) > mangoWeeklyMax {
		out = out[len(out)-mangoWeeklyMax:]
	}
	return out
}

// mangoEvents builds the page's markers from the panel's: a row whose date is
// not a calendar day is dropped, and what is stripped and capped like every
// other string. A list over the cap keeps its newest events, the same end of the
// list the trend's cap keeps.
func mangoEvents(in []mangoEvent) []MangoEvent {
	out := make([]MangoEvent, 0, len(in))
	for _, e := range in {
		if !mangoDay(e.Date) {
			continue
		}
		out = append(out, MangoEvent{Date: e.Date, What: cloudText(e.What, mangoFreeTextMax)})
	}
	if len(out) > mangoEventsMax {
		out = out[len(out)-mangoEventsMax:]
	}
	return out
}

// mangoEstimateBands builds the page's estimate profile from the panel's: a row
// whose shares are not proportions or whose landings are negative is dropped,
// since it is not a count the writer measured, and the rest keep the writer's
// numbers with their name stripped and capped like every other panel string.
// The writer orders the bands narrowest first, so a list over the cap keeps the
// first five.
func mangoEstimateBands(in []mangoBand) []MangoBand {
	out := make([]MangoBand, 0, len(in))
	for _, b := range in {
		if b.Landings < 0 || !mangoFraction(b.RejectedShare) || !mangoFraction(b.OverrunShare) {
			continue
		}
		out = append(out, MangoBand{
			Band:          cloudText(b.Band, mangoFreeTextMax),
			Landings:      b.Landings,
			RejectedShare: b.RejectedShare,
			OverrunShare:  b.OverrunShare,
			Thin:          b.Thin,
		})
		if len(out) == mangoEstimateBandsMax {
			break
		}
	}
	return out
}

// mangoDay reports whether s is a calendar day in the writer's date format. The
// layout has no time of day, so a timestamp is not a day this page can place.
func mangoDay(s string) bool {
	_, err := time.Parse(mangoDayLayout, s)
	return err == nil
}
