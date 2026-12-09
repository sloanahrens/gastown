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

// TestSeatProvidersCheck: Run asks only per-seat profiles' gateways once each,
// reports their verdict, skips when none is on, and warns when a seam fails.
func TestSeatProvidersCheck(t *testing.T) {
	t.Parallel()
	names := strings.Fields("reh-alpha reh-beta reh-gamma reh-delta reh-epsilon")
	on := seatProviderProfile{Name: "rehearsal", Gateway: "gw-reh", PerSeat: true}
	off := seatProviderProfile{Name: "push", Gateway: "gw-push"}
	seamErr := errors.New("seam failed")
	tests := []struct {
		name        string
		profiles    []seatProviderProfile
		profilesErr error
		namesErr    error
		missing     []string
		missingErr  error
		status      CheckStatus
		want        []string
		calls       int
	}{
		{"two of five missing", []seatProviderProfile{on, off}, nil, nil, []string{"reh-alpha", "reh-gamma"}, nil, StatusError, []string{"2", on.Gateway, "reh-alpha", "reh-gamma"}, 1},
		{"none missing", []seatProviderProfile{on}, nil, nil, nil, nil, StatusOK, []string{on.Name, on.Gateway}, 1},
		{"per-seat off", []seatProviderProfile{off}, nil, nil, nil, nil, StatusSkipped, []string{"per-seat"}, 0},
		{"profiles unread", nil, seamErr, nil, nil, nil, StatusWarning, []string{"unverified", seamErr.Error()}, 0},
		{"seat names unread", []seatProviderProfile{on}, nil, seamErr, nil, nil, StatusWarning, []string{"unverified", seamErr.Error()}, 0},
		{"gateway unasked", []seatProviderProfile{on}, nil, nil, nil, seamErr, StatusWarning, []string{"unverified", seamErr.Error()}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var asked []string
			got := NewSeatProvidersCheck(
				func() ([]seatProviderProfile, error) { return tt.profiles, tt.profilesErr },
				func() ([]string, error) { return names, tt.namesErr },
				func(gateway string, ask []string) ([]string, error) {
					asked = append(asked, gateway)
					if !slices.Equal(ask, names) {
						t.Errorf("asked for %q, want the seat names", ask)
					}
					return tt.missing, tt.missingErr
				},
			).Run(&CheckContext{})
			if got.Status != tt.status {
				t.Fatalf("status = %v, want %v", got.Status, tt.status)
			}
			text := strings.Join(append([]string{got.Message}, got.Details...), "; ")
			for _, want := range tt.want {
				if !strings.Contains(text, want) {
					t.Errorf("%q lacks %q", text, want)
				}
			}
			if len(asked) != tt.calls || len(asked) > 0 && asked[0] != on.Gateway {
				t.Errorf("gateway asked %q, want %d call(s) to %q", asked, tt.calls, on.Gateway)
			}
		})
	}
}
