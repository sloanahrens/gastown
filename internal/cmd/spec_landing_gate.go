package cmd

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/dispatch"
)

// specLandingGate answers once per tick whether the landing queue holds a rig,
// so its candidates cost one read. A rework drains the queue and a nil hook
// holds nothing, so neither asks.
type specLandingGate struct {
	hook  func(rig string) (string, error)
	asked map[string]string // rig's reason; a present empty entry means asked and not held
}

// newSpecLandingGate returns a gate over hook for one tick.
func newSpecLandingGate(hook func(rig string) (string, error)) *specLandingGate {
	return &specLandingGate{hook: hook, asked: make(map[string]string)}
}

// hold returns the reason the queue holds rig and the tick's notice when it
// cannot be read. One read serves every candidate of a rig and one notice
// reports it; a failed read holds nothing.
func (g *specLandingGate) hold(rig string, labels []string) (reason, notice string) {
	if g.hook == nil || dispatch.HasLabel(labels, reworkLabel) {
		return "", ""
	}
	if reason, ok := g.asked[rig]; ok {
		return reason, ""
	}
	reason, err := g.hook(rig)
	if err != nil {
		reason, notice = "", fmt.Sprintf("%s: cannot read the landing queue, dispatching without the limit: %s", rig, firstErrLine(err))
	}
	g.asked[rig] = reason
	return reason, notice
}
