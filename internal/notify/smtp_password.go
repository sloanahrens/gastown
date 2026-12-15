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
	pass, reason := smtpPasswordValue(data)
	if reason != "" {
		return "", warning, fmt.Errorf("smtp_user is set but %s cannot be read as %s (%s): the email was not sent", path, config.SMTPPasswordKey, reason)
	}
	if pass == "" {
		return "", warning, fmt.Errorf("smtp_user is set but %s sets no %s: the email was not sent", path, config.SMTPPasswordKey)
	}
	return pass, warning, nil
}

// smtpPasswordValue reads SMTP_PASSWORD from the file, skipping blank and # lines.
func smtpPasswordValue(data []byte) (pass, reason string) {
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "export"); ok && rest != "" && (rest[0] == ' ' || rest[0] == '\t') {
			line = strings.TrimLeft(rest, " \t")
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") || strings.TrimSpace(name) != config.SMTPPasswordKey {
			continue
		}
		v, why := readValue(strings.TrimSpace(value))
		switch {
		case why != "":
			return "", why
		case pass != "" && v != "":
			return "", "two lines set a value"
		case v != "":
			pass = v
		}
	}
	return pass, ""
}

// readValue takes one pair of matching quotes as is; bare text holds no space or tab.
func readValue(v string) (string, string) {
	if v == "" || (v[0] != '"' && v[0] != '\'') {
		if strings.ContainsAny(v, " \t") {
			return "", "an unquoted value holds a space or tab"
		}
		return v, ""
	}
	if end := strings.IndexByte(v[1:], v[0]); end < 0 || end != len(v)-2 {
		return "", "a quote does not close at the end of the value"
	}
	return v[1 : len(v)-1], ""
}
