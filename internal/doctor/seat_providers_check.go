package doctor

import "fmt"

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
