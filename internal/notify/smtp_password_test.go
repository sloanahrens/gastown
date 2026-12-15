package notify

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

// smtpSecret is the password the fixture files hold; no message may carry it.
const smtpSecret = "hunter2-file-secret"

func TestSMTPPassword(t *testing.T) {
	t.Parallel()
	const custom = "/run/custom/smtp.env"
	def := config.DefaultSMTPPassFile
	cases := []struct {
		name       string
		contacts   config.EscalationContacts
		fileAt     string // where the fixture file sits; "" means none
		file       string
		unreadable bool
		wantPass   string
		wantWarn   bool
		wantErr    string // non-empty: an error that names this path
	}{
		{name: "file value", contacts: config.EscalationContacts{SMTPUser: "u"}, fileAt: def, file: "SMTP_PASSWORD=" + smtpSecret, wantPass: smtpSecret},
		{name: "smtp_pass_file override", contacts: config.EscalationContacts{SMTPUser: "u", SMTPPassFile: custom}, fileAt: custom, file: "export SMTP_PASSWORD=\"" + smtpSecret + "\"", wantPass: smtpSecret},
		{name: "absent file", contacts: config.EscalationContacts{SMTPUser: "u"}, wantErr: def},
		{name: "unreadable file", contacts: config.EscalationContacts{SMTPUser: "u"}, fileAt: def, unreadable: true, wantErr: def},
		{name: "file without value", contacts: config.EscalationContacts{SMTPUser: "u"}, fileAt: def, file: "OTHER=" + smtpSecret + "\nSMTP_PASSWORD=", wantErr: def},
		{name: "no user and no file", contacts: config.EscalationContacts{}},
		{name: "settings smtp_pass warns and is unused", contacts: config.EscalationContacts{SMTPUser: "u", SMTPPass: "settings-only"}, fileAt: def, file: "SMTP_PASSWORD=" + smtpSecret, wantPass: smtpSecret, wantWarn: true},
		{name: "settings smtp_pass with absent file warns and refuses", contacts: config.EscalationContacts{SMTPUser: "u", SMTPPass: "settings-only"}, wantWarn: true, wantErr: def},
		{name: "override refusal names override path", contacts: config.EscalationContacts{SMTPUser: "u", SMTPPassFile: custom}, wantErr: custom},
		{name: "export followed by a tab", contacts: config.EscalationContacts{SMTPUser: "u"}, fileAt: def, file: "export\tSMTP_PASSWORD=" + smtpSecret, wantPass: smtpSecret},
		{name: "blank and comment lines are skipped", contacts: config.EscalationContacts{SMTPUser: "u"}, fileAt: def, file: "\n# SMTP_PASSWORD=other\n  \nSMTP_PASSWORD=" + smtpSecret, wantPass: smtpSecret},
		{name: "value is trimmed before it is read", contacts: config.EscalationContacts{SMTPUser: "u"}, fileAt: def, file: "SMTP_PASSWORD= \t" + smtpSecret + " \t", wantPass: smtpSecret},
		{name: "quoted value keeps space and #", contacts: config.EscalationContacts{SMTPUser: "u"}, fileAt: def, file: `SMTP_PASSWORD="pa ss#word"`, wantPass: "pa ss#word"},
		{name: "unquoted trailing # note is refused", contacts: config.EscalationContacts{SMTPUser: "u"}, fileAt: def, file: "SMTP_PASSWORD=" + smtpSecret + " # note", wantErr: def},
		{name: "unquoted value with a tab is refused", contacts: config.EscalationContacts{SMTPUser: "u"}, fileAt: def, file: "SMTP_PASSWORD=" + smtpSecret + "\tx", wantErr: def},
		{name: "unclosed quote is refused", contacts: config.EscalationContacts{SMTPUser: "u"}, fileAt: def, file: "SMTP_PASSWORD=\"" + smtpSecret, wantErr: def},
		{name: "lone quote is refused", contacts: config.EscalationContacts{SMTPUser: "u"}, fileAt: def, file: "SMTP_PASSWORD=\"", wantErr: def},
		{name: "text after a closing quote is refused", contacts: config.EscalationContacts{SMTPUser: "u"}, fileAt: def, file: "SMTP_PASSWORD=\"a\"" + smtpSecret + "\"", wantErr: def},
		{name: "two password lines are refused", contacts: config.EscalationContacts{SMTPUser: "u"}, fileAt: def, file: "SMTP_PASSWORD=" + smtpSecret + "\nexport SMTP_PASSWORD=other", wantErr: def},
		{name: "empty password line does not count as a second", contacts: config.EscalationContacts{SMTPUser: "u"}, fileAt: def, file: "SMTP_PASSWORD=\nSMTP_PASSWORD=" + smtpSecret, wantPass: smtpSecret},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			read := func(path string) ([]byte, error) {
				if path != tc.fileAt {
					return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
				}
				if tc.unreadable {
					return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrPermission}
				}
				return []byte(tc.file), nil
			}
			pass, warning, err := smtpPassword(tc.contacts, read)
			if pass != tc.wantPass {
				t.Errorf("password: got %d bytes, want %d", len(pass), len(tc.wantPass))
			}
			if (warning != "") != tc.wantWarn || (tc.wantWarn && !(strings.Contains(warning, "contacts.smtp_pass") && strings.Contains(warning, def))) {
				t.Errorf("warning = %q, want a warning naming contacts.smtp_pass and %s: %t", warning, def, tc.wantWarn)
			}
			if got := fmt.Sprint(err); (err != nil) != (tc.wantErr != "") || !strings.Contains(got, tc.wantErr) {
				t.Errorf("error = %v, want one naming %q", err, tc.wantErr)
			}
			if strings.Contains(warning+fmt.Sprint(err), smtpSecret) {
				t.Error("a warning or error carries the file's content")
			}
		})
	}
}

// TestSendEscalationEmailRefusesWithoutThePasswordFile drives the sender's
// refusal path: with smtp_user set and no secret file, nothing is sent and the
// error names the configured path.
func TestSendEscalationEmailRefusesWithoutThePasswordFile(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "smtp.env")
	cfg := &config.EscalationConfig{Contacts: config.EscalationContacts{
		SMTPUser:     "u",
		SMTPPassFile: missing,
	}}
	err := sendEscalationEmail(cfg, "gt-test", "high", "test escalation")
	if err == nil {
		t.Fatal("sendEscalationEmail returned nil with a missing password file")
	}
	if !strings.Contains(err.Error(), missing) {
		t.Errorf("error = %v, want one naming %s", err, missing)
	}
}
