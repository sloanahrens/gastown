package doctor

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// TestSeatProvidersVerdict: no missing name is OK, a missing set is an error
// naming at most 20 plus the fix, and an unaskable gateway is a warning.
func TestSeatProvidersVerdict(t *testing.T) {
	t.Parallel()
	const profile, gateway = "rehearsal", "openshell-rehearsal"
	fix := "provision the names with forgejo-provision --seat <name> (operator step), then openshell-providers --seat <name>; see docs/openshell-gateway.md"
	missing := strings.Fields("reh-00 reh-01 reh-02 reh-03 reh-04 reh-05 reh-06 reh-07 reh-08 reh-09 reh-10 reh-11 reh-12 reh-13 reh-14 reh-15 reh-16 reh-17 reh-18 reh-19 reh-20 reh-21 reh-22 reh-23 reh-24")
	unverified := errors.New("gateway unreachable")
	tests := []struct {
		name    string
		got     *CheckResult
		status  CheckStatus
		msg     []string
		details []string
	}{
		{"two of five missing", seatProvidersVerdict(profile, gateway, []string{"reh-alpha", "reh-gamma"}), StatusError, []string{"2", gateway, profile}, []string{"reh-alpha", "reh-gamma", fix}},
		{"none missing", seatProvidersVerdict(profile, gateway, nil), StatusOK, []string{profile, gateway}, nil},
		{"twenty-five missing", seatProvidersVerdict(profile, gateway, missing), StatusError, []string{"25", gateway, profile}, append(append(append([]string{}, missing[:20]...), "and 5 more"), fix)},
		{"unverified", seatProvidersUnverified(unverified), StatusWarning, []string{"unverified", unverified.Error()}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if tt.got.Status != tt.status {
				t.Fatalf("status = %v, want %v", tt.got.Status, tt.status)
			}
			for _, want := range tt.msg {
				if !strings.Contains(tt.got.Message, want) {
					t.Errorf("message %q lacks %q", tt.got.Message, want)
				}
			}
			if tt.details != nil && !slices.Equal(tt.got.Details, tt.details) {
				t.Errorf("details = %q, want %q", tt.got.Details, tt.details)
			}
		})
	}
}
