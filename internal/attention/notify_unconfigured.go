package attention

import "strings"

// NotifyContacts is what the escalation email check read: booleans and the
// read error, never the values (gt-iw8i0d).
type NotifyContacts struct {
	EmailRoute    bool
	HumanEmailSet bool
	SMTPHostSet   bool
	ReadErr       error
}

// NotifyEmailUnconfiguredItems raises the one high item when escalation email
// cannot go out: on a read error, or when a route emails with a contact unset
// (gt-iw8i0d).
func NotifyEmailUnconfiguredItems(c NotifyContacts) []Item {
	var missing []string
	if !c.HumanEmailSet {
		missing = append(missing, "contacts.human_email")
	}
	if !c.SMTPHostSet {
		missing = append(missing, "contacts.smtp_host")
	}
	const where = "the escalation section of settings/config.json (or settings/escalation.json)"
	var summary string
	switch {
	case c.ReadErr != nil:
		summary = "the escalation settings could not be read, so email may not reach the human; check " + where
	case c.EmailRoute && len(missing) > 0:
		summary = "a route emails the human, but these contacts are not set: " + strings.Join(missing, ", ") + "; set them in " + where
	default:
		return nil
	}
	return []Item{{Key: RuleNotifyEmailUnconfigured, Kind: KindNotifyEmailUnconfigured, Severity: SeverityHigh, Summary: summary}}
}
