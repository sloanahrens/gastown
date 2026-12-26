package doctor

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/gtwrap"
)

func TestWrapHostCommandsCheck(t *testing.T) {
	t.Parallel()
	all := strings.Split(gtwrap.GTHostCommandList(), ", ")
	twoMissing := slices.DeleteFunc(slices.Clone(all), func(s string) bool { return s == "maint apply" || s == "town deployer request" })
	tests := []struct {
		name    string
		listed  func() ([]string, error)
		status  CheckStatus
		details []string // exact mismatch when non-nil
		says    string   // text the result must carry
	}{
		{"every command listed", func() ([]string, error) { return all, nil }, StatusOK, nil, ""},
		{"two missing", func() ([]string, error) { return twoMissing, nil }, StatusWarning, []string{"maint apply", "town deployer request"}, ""},
		{"listed errors", func() ([]string, error) { return nil, errors.New("wrap.json is unreadable") }, StatusWarning, nil, "wrap.json is unreadable"},
		{"no lister", nil, StatusWarning, nil, "no wrapper command list source is wired"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			check := &WrapHostCommandsCheck{listed: tt.listed}
			if got := check.Name(); got != "wrap-host-commands" {
				t.Fatalf("Name() = %q, want wrap-host-commands", got)
			}
			got := check.Run(&CheckContext{})
			if check.CanFix() || got.Status != tt.status {
				t.Fatalf("CanFix() = %v, Status = %v, want false and %v: %+v", check.CanFix(), got.Status, tt.status, got)
			}
			if tt.details != nil && !slices.Equal(got.Details, tt.details) {
				t.Fatalf("Details = %q, want %q", got.Details, tt.details)
			}
			if text := got.Message + "\n" + strings.Join(got.Details, "\n"); tt.says != "" && !strings.Contains(text, tt.says) {
				t.Fatalf("result text %q does not carry %q", text, tt.says)
			}
		})
	}
}

func TestWrapHostCommandsConfig(t *testing.T) {
	t.Parallel()
	all := strings.Split(gtwrap.GTHostCommandList(), ", ")
	rest := slices.DeleteFunc(slices.Clone(all), func(s string) bool { return s == "maint plan" || s == "maint apply" })
	tests := []struct {
		name, content string // content is the wrap.json body; empty means no file
		parentFile    bool
		status        CheckStatus
		details       []string
	}{
		{"two commands listed", `{"native":{"gt":{"path":"/bin/gt","subcommands":["maint plan","maint apply"]}}}`, false, StatusWarning, rest},
		{"no native.gt entry", `{"native":{"bd":{"path":"/bin/bd","subcommands":["hooks"]}}}`, false, StatusWarning, all},
		{"no file", "", false, StatusOK, nil},
		{"unparsable JSON", `{"native": @`, false, StatusWarning, nil},
		{"unreadable path", "", true, StatusWarning, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			path := filepath.Join(home, ".config", "gt", "wrap.json")
			switch {
			case tt.parentFile:
				if err := os.WriteFile(filepath.Join(home, ".config"), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			case tt.content != "":
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(tt.content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			got := NewWrapHostCommandsCheck(home).Run(&CheckContext{})
			text := got.Message + "\n" + strings.Join(got.Details, "\n")
			if got.Status != tt.status ||
				(tt.details != nil && !slices.Equal(got.Details, tt.details)) ||
				(tt.status == StatusOK && !strings.Contains(got.Message, "no wrapper config")) ||
				(tt.status == StatusWarning && tt.details == nil && !strings.Contains(text, path)) ||
				strings.Contains(text, "@") {
				t.Fatalf("Result = %+v, text = %q; want status %v, details %q naming %s", got, text, tt.status, tt.details, path)
			}
		})
	}
	if got := NewWrapHostCommandsCheck("").Run(&CheckContext{}); got.Status != StatusWarning || !strings.Contains(got.Message, "home directory is unset") {
		t.Fatalf("unset home: %+v", got)
	}
}
