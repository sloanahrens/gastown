package notify

import (
	"fmt"
	"net/smtp"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

// TestSendEscalationEmailWith drives the sender's password wiring with no network.
func TestSendEscalationEmailWith(t *testing.T) {
	t.Parallel()
	const host, path = "smtp.example.test", "/run/secret/smtp.env"
	noPass := "EMAIL=a@b.test\n"
	file := noPass + "SMTP_PASSWORD=" + smtpSecret + "\n"
	full := config.EscalationContacts{SMTPHost: host, SMTPUser: "u", SMTPPass: "settings-only", SMTPPassFile: path}
	cases := []struct {
		name                         string
		contacts                     config.EscalationContacts
		file                         string
		wantSend, wantAuth, wantWarn bool
	}{
		{"refused warns, no send", full, noPass, false, false, true},
		{"sent warns, authenticates", full, file, true, true, true},
		{"sent without user, nil auth", config.EscalationContacts{SMTPHost: host, SMTPPassFile: path}, file, true, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var auth smtp.Auth
			sends, warned := 0, ""
			read := func(string) ([]byte, error) { return []byte(tc.file), nil }
			send := func(_ string, a smtp.Auth, _ string, _ []string, _ []byte) error { sends++; auth = a; return nil }
			warn := func(f string, args ...any) { warned += fmt.Sprintf(f, args...) }
			err := sendEscalationEmailWith(&config.EscalationConfig{Contacts: tc.contacts}, "gt-test", "high", "test escalation", read, send, warn)
			if (sends == 1) != tc.wantSend || (err == nil) != tc.wantSend || (!tc.wantSend && !strings.Contains(err.Error(), path)) {
				t.Fatalf("sends = %d, err = %v; want sent=%t naming %s", sends, err, tc.wantSend, path)
			}
			if (warned != "") != tc.wantWarn || (tc.wantWarn && !strings.Contains(warned, "contacts.smtp_pass")) {
				t.Errorf("warnings = %q, want smtp_pass=%t", warned, tc.wantWarn)
			}
			if tc.wantAuth && auth == nil {
				t.Fatal("auth = nil, want PlainAuth")
			}
			if tc.wantAuth {
				proto, resp, startErr := auth.Start(&smtp.ServerInfo{Name: host, TLS: true})
				if startErr != nil || proto != "PLAIN" || !strings.Contains(string(resp), smtpSecret) {
					t.Errorf("auth.Start = %q, %v; want PLAIN with the file password", proto, startErr)
				}
			} else if auth != nil {
				t.Error("auth is non-nil with smtp_user empty")
			}
			if leaked := warned + fmt.Sprint(err); strings.Contains(leaked, "EMAIL=") || strings.Contains(leaked, smtpSecret) {
				t.Error("a warning or error carries the secret file content")
			}
		})
	}
}

// An overseer-owned escalation whose route names email:human is emailed once at
// filing; with no contacts it warns instead (ruling 12-08).
func TestOverseerOwnedEscalationIsEmailedAtFiling(t *testing.T) {
	t.Parallel()
	cfg := &config.EscalationConfig{Routes: map[string][]string{"high": {"bead", "email:human"}},
		Contacts: config.EscalationContacts{HumanEmail: "h@example.com", SMTPHost: "smtp.example.com"}}
	req := EscalationRequest{TownRoot: t.TempDir(), Severity: "high", Description: "revert-guard ruling", EscalatedBy: "gastown/polecats/rictus"}
	rec := &recordingSenders{}
	sendNotifications(req, "hq-esc1", cfg, rec.senders())
	cfg.Contacts = config.EscalationContacts{}
	var warned string
	for _, s := range sendNotifications(req, "hq-esc1", cfg, rec.senders()) {
		if s.Channel == "email" {
			warned = s.Warning
		}
	}
	if len(rec.sent) != 1 || warned != "contacts.human_email not configured" {
		t.Errorf("sent %q, warning %q; want one email with contacts and the not-configured warning without", rec.sent, warned)
	}
}
