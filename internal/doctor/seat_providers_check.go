package doctor

import (
	"fmt"
	"slices"
)

// The seat-providers check: its name, its details cap, and the operator fix.
const (
	seatProvidersCheckName   = "seat-providers"
	seatProvidersDetailLimit = 20
	seatProvidersFix         = "provision the names with forgejo-provision --seat <name> (operator step), then openshell-providers --seat <name>; see docs/openshell-gateway.md"
)

// seatProvidersVerdict is the pure seat-providers judgement: no missing name is
// OK, a missing set is an error naming up to 20 of them plus the fix.
func seatProvidersVerdict(profile, gateway string, missing []string) *CheckResult {
	if len(missing) == 0 {
		return &CheckResult{Name: seatProvidersCheckName, Status: StatusOK,
			Message: fmt.Sprintf("profile %s: gateway %s has a provider for every seat name", profile, gateway)}
	}
	details := append([]string{}, missing[:min(len(missing), seatProvidersDetailLimit)]...)
	if extra := len(missing) - seatProvidersDetailLimit; extra > 0 {
		details = append(details, fmt.Sprintf("and %d more", extra))
	}
	return &CheckResult{Name: seatProvidersCheckName, Status: StatusError,
		Message: fmt.Sprintf("profile %s: gateway %s has no provider for %d seat name(s)", profile, gateway, len(missing)),
		Details: append(details, seatProvidersFix)}
}

// seatProvidersUnverified is the warning for a gateway that could not be asked.
func seatProvidersUnverified(err error) *CheckResult {
	return &CheckResult{Name: seatProvidersCheckName, Status: StatusWarning, Message: fmt.Sprintf("unverified: %v", err)}
}

// seatProviderProfile is one sandbox profile's seat-provider setting.
type seatProviderProfile struct {
	Name    string
	Gateway string
	PerSeat bool
}

// SeatProvidersCheck asks each per-seat profile's gateway which seat names have
// no provider; internal/cmd wires its seams (gt-rbpuzs).
type SeatProvidersCheck struct {
	BaseCheck
	profiles  func() ([]seatProviderProfile, error)
	seatNames func() ([]string, error)
	missing   func(gateway string, names []string) ([]string, error)
}

// NewSeatProvidersCheck creates the check over its profile, seat-name and
// gateway-question seams.
func NewSeatProvidersCheck(profiles func() ([]seatProviderProfile, error), seatNames func() ([]string, error), missing func(gateway string, names []string) ([]string, error)) *SeatProvidersCheck {
	return &SeatProvidersCheck{
		BaseCheck: BaseCheck{
			CheckName:        seatProvidersCheckName,
			CheckDescription: "Report seat names with no provider on each per-seat profile's gateway",
			CheckCategory:    CategoryInfrastructure,
		},
		profiles: profiles, seatNames: seatNames, missing: missing,
	}
}

// Run asks every profile with per-seat providers on its gateway once and
// returns the first verdict that is not OK. A failed read or question is
// unverified, never OK and never a skip.
func (c *SeatProvidersCheck) Run(_ *CheckContext) *CheckResult {
	profiles, err := c.profiles()
	if err != nil {
		return seatProvidersUnverified(fmt.Errorf("reading profiles: %w", err))
	}
	on := slices.DeleteFunc(slices.Clone(profiles), func(p seatProviderProfile) bool { return !p.PerSeat })
	if len(on) == 0 {
		return &CheckResult{Name: seatProvidersCheckName, Status: StatusSkipped,
			Message: "no profile has per-seat providers on, so no gateway was asked"}
	}
	names, err := c.seatNames()
	if err != nil {
		return seatProvidersUnverified(fmt.Errorf("reading seat names: %w", err))
	}
	for _, p := range on {
		missing, err := c.missing(p.Gateway, names)
		if err != nil {
			return seatProvidersUnverified(fmt.Errorf("asking gateway %s: %w", p.Gateway, err))
		}
		if verdict := seatProvidersVerdict(p.Name, p.Gateway, missing); verdict.Status != StatusOK {
			return verdict
		}
	}
	return seatProvidersVerdict(on[0].Name, on[0].Gateway, nil)
}
