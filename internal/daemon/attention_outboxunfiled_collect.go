package daemon

import (
	"context"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/session"
)

// collectOutboxUnfiled raises the items for the seats whose outbox request has
// failed to file on consecutive polls, from the failure counts the source
// reads. A nil source raises nothing. A seat the source no longer holds raises
// no item, so its item clears on this tick (gt-zulw5c).
func (s *attentionSources) collectOutboxUnfiled(context.Context) ([]attention.Item, error) {
	if s.outboxUnfiled == nil {
		return nil, nil
	}
	return attention.OutboxUnfiledItems(s.outboxUnfiled()), nil
}

// productionOutboxUnfiled is the source the daemon's attention tick reads: the
// failure counts of the outbox poll's record for the town root, each seat with
// the rig its sandbox record names (gt-zulw5c).
func (d *Daemon) productionOutboxUnfiled() func() []attention.OutboxUnfiled {
	townRoot := d.config.TownRoot
	return func() []attention.OutboxUnfiled {
		fails := d.outboxPollFiledRecord(townRoot).failures()
		out := make([]attention.OutboxUnfiled, 0, len(fails))
		for _, f := range fails {
			out = append(out, attention.OutboxUnfiled{
				Seat:  f.Seat,
				Rig:   outboxUnfiledRig(townRoot, f.Seat),
				Bead:  f.Bead,
				Cause: f.Cause,
				Count: f.Count,
			})
		}
		return out
	}
}

// outboxUnfiledRig is the rig the seat's sandbox record names. A record that is
// absent or cannot be read gives an empty rig, so the item still raises without
// a rig rather than being dropped (gt-zulw5c).
func outboxUnfiledRig(townRoot, seat string) string {
	rec, ok, err := session.ReadSandboxRecord(townRoot, seat)
	if err != nil || !ok {
		return ""
	}
	return rec.Rig
}
