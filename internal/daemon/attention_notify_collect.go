package daemon

import (
	"context"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/config"
)

// collectNotifyEmailUnconfigured raises the escalation email item from the
// contacts the source reads. A nil source raises nothing (gt-iw8i0d).
func (s *attentionSources) collectNotifyEmailUnconfigured(context.Context) ([]attention.Item, error) {
	if s.notifyContacts == nil {
		return nil, nil
	}
	return attention.NotifyEmailUnconfiguredItems(s.notifyContacts()), nil
}

// productionNotifyContacts loads the town's escalation settings each tick; a load
// error is a read error, and no contact value leaves here (gt-iw8i0d).
func (d *Daemon) productionNotifyContacts() func() attention.NotifyContacts {
	townRoot := d.config.TownRoot
	return func() attention.NotifyContacts {
		cfg, err := config.LoadOrCreateEscalationConfig(config.EscalationConfigPath(townRoot))
		if err != nil {
			return attention.NotifyContacts{ReadErr: err}
		}
		c := attention.NotifyContacts{HumanEmailSet: cfg.Contacts.HumanEmail != "", SMTPHostSet: cfg.Contacts.SMTPHost != ""}
		for _, actions := range cfg.Routes {
			c.EmailRoute = c.EmailRoute || slices.ContainsFunc(actions, func(a string) bool {
				return strings.HasPrefix(a, "email:")
			})
		}
		return c
	}
}
