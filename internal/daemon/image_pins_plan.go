package daemon

// The pin refresh planner decides, from the four pins' reads and
// the one refresh bead that may already be open, whether the daemon files a
// shaped bead for a polecat to land. Filing nothing is the normal state: the
// patrol ticks far more often than a pin trails by the file threshold.

import (
	"fmt"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/daemonimage"
	"github.com/steveyegge/gastown/internal/townhealth"
)

const (
	// imagePinsRefreshStuck is how long an open refresh bead may sit before
	// the planner raises image-pins-refresh-stuck. Three hours is long enough
	// that one gate and one landing of the bead are not the item.
	imagePinsRefreshStuck = 3 * time.Hour
	// imagePinsRefreshStuckKey is the one item this half of the planner
	// raises. There is one open refresh bead at a time, so one key holds it.
	imagePinsRefreshStuckKey = "image-pins-refresh-stuck"
	// imagePinsStaleBehind is how many commits behind its tip a pin must be
	// before the planner raises image-pins-stale for it. The operator approved
	// stale at 30 on 2026-11-14; the drift guard's
	// daemonimage.MaxPinBehind is the bound that stops a roll.
	imagePinsStaleBehind = 30
	// imagePinsFileBehind is how many commits behind its tip a pin must be
	// before the planner files a refresh bead. It sits below the threshold
	// `gt daemon image pins` keeps, daemonimage.PinRefreshBehind, and below
	// imagePinsStaleBehind; both sit under the drift guard's
	// daemonimage.MaxPinBehind. The patrol ticks every 30 minutes by default,
	// so tick, dispatch and landing must fit in the margin under that bound:
	// 15 leaves 25 commits, about 75 minutes at a commit every three minutes.
	imagePinsFileBehind = 15
	// imagePinsFileAge is how much older than its source's tip a pin's commit
	// may be before the planner files a refresh bead: two days under the drift
	// guard's daemonimage.MaxPinAge bound, so a low-traffic source the commit
	// count never catches still lands a refresh before the guard refuses the
	// build. Both read the age from committer times, as Age does.
	// The margin is two days, not one: the refresh must land, not just be
	// filed, inside it. The same bound is how long a pin may have trailed its
	// source's tip, however few commits behind it is and however new the tip
	// is, so a source that moves in bursts files too.
	imagePinsFileAge = daemonimage.MaxPinAge - 48*time.Hour
	// imagePinsStaleKey and imagePinsUnreadableKey are the per-pin items this
	// planner raises. Each names its pin in ImagePinItem.Pin.
	imagePinsStaleKey      = "image-pins-stale"
	imagePinsUnreadableKey = "image-pins-unreadable"
	// imagePinsErrMax is how many characters of a failed read's error the
	// unreadable item carries, so a long error a command prints cannot push the
	// item past one line.
	imagePinsErrMax = 300
)

// ImagePinState is one image pin as the planner sees it: the pin file's name
// and pinned commit, the source tip the read returned, how many commits the pin
// trails it, and the error when that pin's read failed.
type ImagePinState struct {
	Name   string
	Pin    string
	Tip    string
	Behind int
	// Total is every commit the pin trails its source tip by, relevant to its
	// inputs or not: the compare API's total_commits. A pin with an input list
	// has Behind counted through its inputs and Total from the compare, so the
	// planner can say "N touching its inputs of M behind"; a pin
	// with no input list has Total equal to Behind.
	Total int
	// Age is the tip's committer time minus the pin's, zero where it was not
	// read. A pin at its tip has not aged against it, so Age files nothing
	// there however the field reads.
	Age time.Duration
	// BehindSince is the oldest committer time among the commits the pin trails
	// its source tip by, zero where it was not read. A pin at its tip has
	// trailed nothing, so it carries no time.
	BehindSince time.Time
	// Err is the read failure for this pin. Its distance from the tip is
	// unknown, so the planner never files on it, whatever Behind holds.
	Err error
	// AgeErr is a read failure the pin's commit count survives: fillImagePinAges
	// records the age's, and fillImagePinBehindSince the behind-since read's. The
	// pin's commit count and tip were read, so the planner's commit-count rules
	// still apply to it, and it raises an image-pins-unreadable item for the
	// pin.
	AgeErr error
	// CloudCheck counts the trailed commits touching the cloud check's inputs, for
	// devops only. CloudCheckErr is that count's failure: the count is unknown, not
	// zero, so the planner raises image-pins-unreadable and files nothing by it.
	CloudCheck    int
	CloudCheckErr error
	// LacksFloor marks a bd pin whose own commit does not hold the samples
	// build, read when that commit is not its source's tip. It is
	// set before the lag read, so a state with an Err may carry it; the planner
	// files only on a pin whose Err is nil.
	LacksFloor bool
}

// ImagePinRefreshBead is an open refresh bead the planner found: the id the
// item names, and when it was opened.
type ImagePinRefreshBead struct {
	ID       string
	OpenedAt time.Time
}

// ImagePinItem is one attention item the planner raises. The patrol publishes
// it as an attention item with the kind and rule that belong to its key. Pin
// names the pin a per-pin item is about; it is empty for the refresh-stuck item,
// which is about the open bead.
type ImagePinItem struct {
	Key      string
	Pin      string
	Severity attention.Severity
	Summary  string
}

// ImagePinPlan is the planner's decision for one tick.
type ImagePinPlan struct {
	// File names the pins a refresh bead is filed for, in the order the
	// states arrived. Empty means file none: no pin trails by the file
	// threshold, or a refresh bead is already open.
	File []ImagePinState
	// Unreadable names the pins whose read failed this tick, in the order the
	// states arrived, so a failed read is told apart from a fresh pin. Each has
	// an image-pins-unreadable item in Items.
	Unreadable []string
	// Items are the conditions this tick raises.
	Items []ImagePinItem
}

// PlanImagePins decides whether the daemon files a refresh bead and which pins
// it names, and raises the items the states show now. A pin files at
// imagePinsFileBehind commits behind its source tip, below the pins command's
// threshold so the refresh lands before the guard; a pin that is not at its tip
// also files once its commit is imagePinsFileAge older than the tip, whatever
// its count, and a pin whose own commit lacks the samples build files at once;
// a devops pin with a commit touching its cloud check's inputs files at once
// when CloudCheck is at least 1.
// A pin whose oldest trailed commit is imagePinsFileAge before now files too,
// however few commits it trails and however new the tip. A pin whose read
// failed never files and is named in Unreadable,
// and raises image-pins-unreadable carrying its read error:
// its distance is unknown, so it is never treated as fresh. A pin whose age read failed keeps its count rules and
// raises image-pins-unreadable naming its unreadable age. A pin whose cloud
// check count failed files nothing by that rule and raises image-pins-unreadable
// naming the failed count; a pin with both raises one item naming both. A pin
// imagePinsStaleBehind commits behind or more raises image-pins-stale. These
// pin items are raised whether or not a refresh bead is open. An open refresh
// bead blocks a second file and raises image-pins-refresh-stuck once it is
// older than imagePinsRefreshStuck. A bead
// with no OpenedAt raises that item too: an age that cannot be shown to be
// under the bound is not fresh.
func PlanImagePins(pins []ImagePinState, open *ImagePinRefreshBead, now time.Time) ImagePinPlan {
	var plan ImagePinPlan
	for _, pin := range pins {
		if pin.Err != nil {
			// Behind is not trusted with a failed read: the pin's distance is
			// unknown, so the Behind check below must not see this pin at all.
			plan.Unreadable = append(plan.Unreadable, pin.Name)
			plan.Items = append(plan.Items, ImagePinItem{
				Key:      imagePinsUnreadableKey,
				Pin:      pin.Name,
				Severity: attention.SeverityMedium,
				Summary:  unreadableSummary(pin),
			})
			continue
		}
		if pin.Behind >= imagePinsStaleBehind {
			plan.Items = append(plan.Items, ImagePinItem{
				Key:      imagePinsStaleKey,
				Pin:      pin.Name,
				Severity: attention.SeverityMedium,
				Summary:  fmt.Sprintf("image pin %s is %s its source's origin/main, at or over the %d-commit stale bound", pin.Name, pinBehindPhrase(pin), imagePinsStaleBehind),
			})
		}
		if pin.AgeErr != nil || pin.CloudCheckErr != nil {
			// One item per pin: the attention key carries the pin, so a second
			// item would replace the first and drop one unreadable cause.
			summary := fmt.Sprintf("image pin %s: its age could not be read, so only its commit count rules apply", pin.Name)
			if pin.CloudCheckErr != nil {
				summary = fmt.Sprintf("image pin %s: the commits touching its cloud check inputs could not be counted, so only its other rules apply", pin.Name)
				if pin.AgeErr != nil {
					summary = fmt.Sprintf("image pin %s: its age could not be read and the commits touching its cloud check inputs could not be counted, so only its other rules apply", pin.Name)
				}
			}
			plan.Items = append(plan.Items, ImagePinItem{
				Key:      imagePinsUnreadableKey,
				Pin:      pin.Name,
				Severity: attention.SeverityMedium,
				Summary:  summary,
			})
		}
		// A source that moves rarely ages past the guard's bound with few
		// commits behind it, so an old commit files too; a pin at its tip has
		// not aged against it. A pin that has trailed its source for the same
		// age files however new the tip, so a source that moves in bursts is
		// not missed by both clocks. A bd pin whose own commit lacks the samples
		// build files whatever its count and age, and a devops pin with a commit
		// touching the cloud check's inputs files at once. Err was handled above.
		if pin.Behind >= imagePinsFileBehind || (pin.Tip != pin.Pin && pin.Age >= imagePinsFileAge) || pin.LacksFloor || pinTrailedTooLong(pin, now) || pin.CloudCheck >= 1 {
			plan.File = append(plan.File, pin)
		}
	}
	if open == nil {
		return plan
	}
	// One refresh bead at a time: the pins it names are the ones a second bead
	// would race it for, so the file decision waits for it to land.
	plan.File = nil
	if item, raised := refreshStuckItem(open, now); raised {
		plan.Items = append(plan.Items, item)
	}
	return plan
}

// pinHasInputCount is whether a pin's distance is said as "N touching its inputs
// of M behind": the pin has an input list, whose commits Behind counts, and a
// Total the compare read. A pin with no input list has Total equal to Behind,
// so "touching its inputs" would be false for it.
func pinHasInputCount(pin ImagePinState) bool {
	return len(daemonimage.PinInputPaths(pin.Name)) > 0 && pin.Total > 0
}

// pinBehindPhrase says how far a pin trails its source's origin/main, without
// the source's name: both counts for a pin pinHasInputCount holds, and today's
// commit count otherwise.
func pinBehindPhrase(pin ImagePinState) string {
	if pinHasInputCount(pin) {
		return fmt.Sprintf("%d touching its inputs of %d behind", pin.Behind, pin.Total)
	}
	return fmt.Sprintf("%d commits behind", pin.Behind)
}

// pinTrailedTooLong is whether a pin has trailed its source's tip for
// imagePinsFileAge by now: the oldest commit it trails was committed at least
// that long before now, so the pin files however few commits it trails and
// however new the tip is. A zero BehindSince is a read that did not happen, so
// it files nothing.
func pinTrailedTooLong(pin ImagePinState, now time.Time) bool {
	return !pin.BehindSince.IsZero() && now.Sub(pin.BehindSince) >= imagePinsFileAge
}

// unreadableSummary is the image-pins-unreadable item for a pin whose read
// failed: the read error's text, its line breaks turned to spaces and cut to
// imagePinsErrMax characters, inside the sentence that says the pin is not
// counted as fresh and no refresh bead is filed for it. The item is one line
// because a multi-line bd floor guard's error is the case it exists for; an
// error whose text is empty keeps the sentence alone.
func unreadableSummary(pin ImagePinState) string {
	const notFresh = "; it is not counted as fresh, and no refresh bead is filed for it"
	errText := strings.TrimSpace(strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(pin.Err.Error()))
	if runes := []rune(errText); len(runes) > imagePinsErrMax {
		errText = string(runes[:imagePinsErrMax])
	}
	if errText == "" {
		return fmt.Sprintf("image pin %s cannot be read: it is not counted as fresh, and no refresh bead is filed for it", pin.Name)
	}
	return fmt.Sprintf("image pin %s cannot be read: %s%s", pin.Name, errText, notFresh)
}

// refreshStuckItem is the image-pins-refresh-stuck item for an open refresh
// bead, and whether this tick raises it: an open bead that is past
// imagePinsRefreshStuck, or whose age is not recorded.
func refreshStuckItem(open *ImagePinRefreshBead, now time.Time) (ImagePinItem, bool) {
	if open.OpenedAt.IsZero() {
		// An age nobody recorded cannot be shown to be under the bound, and a
		// duration measured from the zero time would print as a saturated
		// number, so the summary says the age is unknown.
		return ImagePinItem{
			Key:      imagePinsRefreshStuckKey,
			Severity: attention.SeverityMedium,
			Summary:  fmt.Sprintf("refresh bead %s is open and its age is unknown: the image pins wait for it to land", open.ID),
		}, true
	}
	age := now.Sub(open.OpenedAt)
	if age <= imagePinsRefreshStuck {
		return ImagePinItem{}, false
	}
	// Medium: only the drift guard's 40-commit bound stops a roll, so this
	// asks the overseer to look before a pin gets there.
	return ImagePinItem{
		Key:      imagePinsRefreshStuckKey,
		Severity: attention.SeverityMedium,
		Summary:  fmt.Sprintf("refresh bead %s open %s: the image pins wait for it to land", open.ID, townhealth.Short(age)),
	}, true
}
