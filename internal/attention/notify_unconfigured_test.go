package attention

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// TestNotifyEmailUnconfiguredItems: a read error raises, an emailing route with
// a contact unset raises naming the missing keys, anything else raises nothing
// (gt-iw8i0d).
func TestNotifyEmailUnconfiguredItems(t *testing.T) {
	t.Parallel()

	const human, smtp = "contacts.human_email", "contacts.smtp_host"
	tests := []struct {
		name  string
		in    NotifyContacts
		want  int
		named []string
	}{
		{"read error", NotifyContacts{ReadErr: errors.New("read failed")}, 1, nil},
		{"human missing alone", NotifyContacts{EmailRoute: true, SMTPHostSet: true}, 1, []string{human}},
		{"smtp missing alone", NotifyContacts{EmailRoute: true, HumanEmailSet: true}, 1, []string{smtp}},
		{"both missing", NotifyContacts{EmailRoute: true}, 1, []string{human, smtp}},
		{"both set", NotifyContacts{EmailRoute: true, HumanEmailSet: true, SMTPHostSet: true}, 0, nil},
		{"no emailing route", NotifyContacts{}, 0, nil},
	}
	for _, tc := range tests {
		got := NotifyEmailUnconfiguredItems(tc.in)
		if len(got) != tc.want {
			t.Errorf("%s: got %d items, want %d", tc.name, len(got), tc.want)
			continue
		}
		for _, it := range got {
			if it.Key != RuleNotifyEmailUnconfigured || it.Kind != KindNotifyEmailUnconfigured || it.Severity != SeverityHigh {
				t.Errorf("%s: item = %+v", tc.name, it)
			}
			for _, key := range []string{human, smtp} {
				if named := slices.Contains(tc.named, key); strings.Contains(it.Summary, key) != named {
					t.Errorf("%s: summary %q names %q = %v, want %v", tc.name, it.Summary, key, !named, named)
				}
			}
		}
	}
}

// TestNotifyEmailUnconfiguredRegistration: the kind is listed, maps to the rule,
// the rule wakes, and the operator owns it (gt-iw8i0d).
func TestNotifyEmailUnconfiguredRegistration(t *testing.T) {
	t.Parallel()

	if !slices.Contains(Kinds(), KindNotifyEmailUnconfigured) {
		t.Errorf("Kinds() does not list %q", KindNotifyEmailUnconfigured)
	}
	if got := RuleFor(Item{Kind: KindNotifyEmailUnconfigured}); got != RuleNotifyEmailUnconfigured {
		t.Errorf("RuleFor(%q) = %q, want %q", KindNotifyEmailUnconfigured, got, RuleNotifyEmailUnconfigured)
	}
	if f, ok := Flags(RuleNotifyEmailUnconfigured); !ok || f != flagsWake {
		t.Errorf("Flags(%q) = %+v (found %v), want flagsWake", RuleNotifyEmailUnconfigured, f, ok)
	}
	if got := RuleOwner(RuleNotifyEmailUnconfigured); got != OwnerOperator {
		t.Errorf("RuleOwner(%q) = %q, want %q", RuleNotifyEmailUnconfigured, got, OwnerOperator)
	}
}
