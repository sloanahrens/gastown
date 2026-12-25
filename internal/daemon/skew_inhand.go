package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/daemonimage"
)

// skewInHand reports whether a skew is in hand: a pin that does not begin with
// installed is in hand, returned as one line naming the tool and the pin's
// short sha; a pin that begins with installed returns what skewOpenRefresh
// returns, one line naming the pins file's open refresh bead or an empty
// string. It compares commits rather than age, so a rolled-back pin is in hand
// too. A pin or refresh-bead lookup that cannot be read is an error.
func (d *Daemon) skewInHand(ctx context.Context, tool, installed string) (string, error) {
	pin, err := d.skewPinned(ctx, tool)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(pin, installed) {
		return d.skewOpenRefresh()
	}
	return fmt.Sprintf("the installed %s is %s and the pins file already pins %s",
		tool, shortOMSHA(installed), shortOMSHA(pin)), nil
}

// skewOpenRefresh reports whether the pins file's refresh bead is open: the
// one open bead is in hand, returned as one line naming its id; no open bead
// is an empty string. A lookup that fails, two open refresh beads, or an open
// bead whose created time does not parse is an error with an empty line.
func (d *Daemon) skewOpenRefresh() (string, error) {
	open, err := imagePinsOpenRefreshBead(d.imagePinsBeads().List)
	if err != nil {
		return "", err
	}
	if open == nil {
		return "", nil
	}
	return fmt.Sprintf("the pins file's refresh bead %s is open", open.ID), nil
}

// skewFirstSighting holds back the first sighting of an unhandled skew so the
// planner's tick gets a turn before the hourly monitor alarms: the first call
// sets *unfiled and returns an error, and a call with *unfiled already set
// returns nil. A nil flag is refused rather than dereferenced.
func (d *Daemon) skewFirstSighting(unfiled *bool) error {
	if unfiled == nil {
		return errors.New("skewFirstSighting: unfiled flag is nil")
	}
	if *unfiled {
		return nil
	}
	*unfiled = true
	return errors.New("the skew has no landed pin and no open refresh bead; it escalates if the next check reads the same")
}

// hmSkewInHand applies the landed-pin rule to one hm reading: a behind reading
// whose pin on main names a different commit than the installed hm is in hand,
// so it comes back not behind, and the line saying so is logged once per
// change. A reading with an error passes through as it came and keeps the
// unfiled flag; one not behind, or one in hand, clears it. A pin that is
// installed with no open refresh bead is held by skewFirstSighting on its first
// sighting; an unreadable pin becomes the reading's error with behind false.
func (d *Daemon) hmSkewInHand(r hmSkewReading) hmSkewReading {
	if r.err != nil {
		return r
	}
	if !r.behind {
		d.hmSkew.unfiled = false
		return r
	}
	line, err := d.skewInHand(d.ctx, "hm", r.installed)
	if err != nil {
		r.behind = false
		r.err = err
		return r
	}
	if line == "" {
		d.hmSkew.lastInHand = "" // a later in-hand line is a new change
		if err := d.skewFirstSighting(&d.hmSkew.unfiled); err != nil {
			r.behind = false
			r.err = err
		}
		return r
	}
	// The monitor reads the pin each pass; lastInHand logs the line once per change.
	if line != d.hmSkew.lastInHand {
		d.hmSkew.lastInHand = line
		d.logger.Printf("hm_skew: %s", line)
	}
	d.hmSkew.unfiled = false
	r.behind = false
	return r
}

// skewPinned reads the pins file on main and returns the commit it pins for
// tool (hm or om). A checkout or file that cannot be read, a file that does not
// parse, and a tool the file does not name are errors with an empty commit.
func (d *Daemon) skewPinned(ctx context.Context, tool string) (string, error) {
	data, err := d.readImagePinsFile(ctx)
	if err != nil {
		return "", fmt.Errorf("skew pinned %s: %w", tool, err)
	}
	ownerOf := func() (string, error) { return config.ResolveForgeOwner(d.config.TownRoot) }
	pins, err := parseImagePins(data, ownerOf)
	if err != nil {
		return "", fmt.Errorf("skew pinned %s: %s: %w", tool, daemonimage.PinsPath, err)
	}
	for _, pin := range pins {
		if pin.Name == tool {
			return pin.Commit, nil
		}
	}
	return "", fmt.Errorf("skew pinned %s: %s does not name that tool", tool, daemonimage.PinsPath)
}
