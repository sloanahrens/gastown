package metrics

import (
	"regexp"
	"time"
)

// daemonEvent is one decision the daemon log records, reduced to its kind and
// ids: the message text is dropped, so the town corpus never holds it.
type daemonEvent struct {
	At                      time.Time
	Kind, Rig, Bead, Detail string
}

const (
	// daemonLogStamp is the timestamp Go's log package writes by default.
	daemonLogStamp = "2006/01/02 15:04:05"
	// daemonBead matches a bead id such as gt-abc123, or a child such as gt-4k3fj.9.
	daemonBead = `([a-z]+-[a-z0-9]+(?:\.[0-9]+)*)`
)

// The six forms of daemon line, anchored to the start of the message. Each
// captures the fields its event keeps, in the order parseDaemonEvent reads them.
var (
	daemonSlungRe    = regexp.MustCompile(`^spec_dispatch: dispatched: ` + daemonBead + `: slung to ([^/\s]+)/\S+ on (\S+)`)
	daemonRefusedRe  = regexp.MustCompile(`^spec_dispatch: refused: ` + daemonBead + `: spec lint refused: ([^:\s]+): `)
	daemonLandedRe   = regexp.MustCompile(`^landing_worker: ([^:\s]+): ` + daemonBead + `: landed \S+ on main`)
	daemonRedMainRe  = regexp.MustCompile(`^landing_worker: ([^:\s]+): red-main: status: main (GREEN|RED) at `)
	daemonPostLandRe = regexp.MustCompile(`^landing_worker: ([^:\s]+): post-land: (green|waiting|pending|red) at \S+ \(landed by ` + daemonBead + `\): `)
	daemonSeatEndRe  = regexp.MustCompile(`^sandbox seat end ([^/\s]+)/[^:\s]+: .*?\bits bead ` + daemonBead + `\b`)
)

// parseDaemonEvent reads one daemon log line as an event, its time read in loc.
// A line with no leading log timestamp, or one that matches none of the six
// forms, is not an event: it returns false.
func parseDaemonEvent(line string, loc *time.Location) (daemonEvent, bool) {
	n := len(daemonLogStamp)
	if len(line) <= n || line[n] != ' ' {
		return daemonEvent{}, false
	}
	at, err := time.ParseInLocation(daemonLogStamp, line[:n], loc)
	if err != nil {
		return daemonEvent{}, false
	}
	msg := line[n+1:]
	if m := daemonSlungRe.FindStringSubmatch(msg); m != nil {
		return daemonEvent{At: at, Kind: "slung", Rig: m[2], Bead: m[1], Detail: m[3]}, true
	}
	if m := daemonRefusedRe.FindStringSubmatch(msg); m != nil {
		return daemonEvent{At: at, Kind: "refused", Bead: m[1], Detail: m[2]}, true
	}
	if m := daemonLandedRe.FindStringSubmatch(msg); m != nil {
		return daemonEvent{At: at, Kind: "landed", Rig: m[1], Bead: m[2]}, true
	}
	if m := daemonRedMainRe.FindStringSubmatch(msg); m != nil {
		return daemonEvent{At: at, Kind: "red_main", Rig: m[1], Detail: m[2]}, true
	}
	if m := daemonPostLandRe.FindStringSubmatch(msg); m != nil {
		return daemonEvent{At: at, Kind: "post_land", Rig: m[1], Bead: m[3], Detail: m[2]}, true
	}
	if m := daemonSeatEndRe.FindStringSubmatch(msg); m != nil {
		return daemonEvent{At: at, Kind: "seat_end", Rig: m[1], Bead: m[2]}, true
	}
	return daemonEvent{}, false
}
