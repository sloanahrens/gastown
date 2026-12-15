package notify

import (
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/config"
)

// smtpPassword answers the SMTP auth password from the secret file alone. The
// warning names contacts.smtp_pass when it is set and never carries a value.
// With no smtp_user nothing is read; with one, a file that is absent, unreadable
// or sets no value is an error, so the email is refused, never sent unauthenticated.
func smtpPassword(contacts config.EscalationContacts, readFile func(string) ([]byte, error)) (pass, warning string, err error) {
	path := contacts.SMTPPassFile
	if path == "" {
		path = config.DefaultSMTPPassFile
	}
	if contacts.SMTPPass != "" {
		warning = fmt.Sprintf("contacts.smtp_pass is never used: move the password to %s as %s", path, config.SMTPPasswordKey)
	}
	if contacts.SMTPUser == "" {
		return "", warning, nil
	}
	data, err := readFile(path)
	if err != nil {
		return "", warning, fmt.Errorf("smtp_user is set but %s cannot be read: %w", path, err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		name, value, ok := strings.Cut(strings.TrimPrefix(strings.TrimSpace(line), "export "), "=")
		if v := unquote(strings.TrimSpace(value)); ok && strings.TrimSpace(name) == config.SMTPPasswordKey && v != "" {
			pass = v
		}
	}
	if pass == "" {
		return "", warning, fmt.Errorf("smtp_user is set but %s sets no %s: the email was not sent", path, config.SMTPPasswordKey)
	}
	return pass, warning, nil
}

// unquote strips one pair of matching quotes around s, so "pw" and 'pw' read as pw.
func unquote(s string) string {
	if n := len(s); n >= 2 && strings.ContainsRune(`"'`, rune(s[0])) && s[n-1] == s[0] {
		return s[1 : n-1]
	}
	return s
}
