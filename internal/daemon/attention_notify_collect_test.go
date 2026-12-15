package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/config"
)

// writeEscalationSettings writes the town's escalation settings file as body.
func writeEscalationSettings(t *testing.T, town, body string) {
	t.Helper()
	path := config.EscalationConfigPath(town)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// notifyEmailItems runs the registered collector for the kind (gt-iw8i0d).
func notifyEmailItems(t *testing.T, s *attentionSources) []attention.Item {
	t.Helper()
	items, err := collectorFor(t, s, attention.KindNotifyEmailUnconfigured).collect(t.Context())
	if err != nil {
		t.Fatalf("collector: %v", err)
	}
	return items
}

// TestNotifyEmailUnconfiguredProductionSource: an email route with no contacts
// raises one item; both contacts set raises none.
func TestNotifyEmailUnconfiguredProductionSource(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	d := &Daemon{config: &Config{TownRoot: town}}
	s := &attentionSources{notifyContacts: d.productionNotifyContacts()}
	writeEscalationSettings(t, town, `{"routes":{"high":["bead","email:human"]}}`)
	if items := notifyEmailItems(t, s); len(items) != 1 || items[0].Kind != attention.KindNotifyEmailUnconfigured {
		t.Errorf("an email route with no contacts raised %+v, want the one item", items)
	}

	writeEscalationSettings(t, town, `{"routes":{"high":["bead","email:human"]},"contacts":{"human_email":"ops@example.test","smtp_host":"smtp.example.test"}}`)
	if items := notifyEmailItems(t, s); len(items) != 0 {
		t.Errorf("an email route with both contacts set raised %+v, want none", items)
	}
}

// TestNotifyEmailUnconfiguredUnreadableSettings: a settings file that does not
// parse raises the item saying the settings could not be read.
func TestNotifyEmailUnconfiguredUnreadableSettings(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeEscalationSettings(t, town, `{"routes":`)
	d := &Daemon{config: &Config{TownRoot: town}}

	items := notifyEmailItems(t, &attentionSources{notifyContacts: d.productionNotifyContacts()})
	if len(items) != 1 || !strings.Contains(items[0].Summary, "could not be read") {
		t.Errorf("an unparsable settings file raised %+v, want the one item saying the settings could not be read", items)
	}
}

// TestNotifyEmailUnconfiguredNilSourceRaisesNothing: a nil contacts source
// raises nothing, so existing collector tests see no new item.
func TestNotifyEmailUnconfiguredNilSourceRaisesNothing(t *testing.T) {
	t.Parallel()
	if items := notifyEmailItems(t, &attentionSources{}); len(items) != 0 {
		t.Errorf("a nil source raised %+v, want none", items)
	}
}
