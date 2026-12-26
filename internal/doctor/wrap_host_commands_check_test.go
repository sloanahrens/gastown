package doctor

import (
	"errors"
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
