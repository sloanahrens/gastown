package openshellprov

import "fmt"

// MissingSeatProviders returns, in the order given, the names whose provider
// forgejo-seat-NAME the gateway does not list. A name CreateSeatProviders would
// refuse is missing and is returned as given, never rewritten. One provider list
// answers every name, and a failed list returns an error and no names.
func (c Client) MissingSeatProviders(names []string) ([]string, error) {
	stdout, err := c.listProviders()
	if err != nil {
		return nil, fmt.Errorf("%s: %w, so which seats have no provider is unknown", Name, err)
	}
	var missing []string
	for _, name := range names {
		if !seatNameValid(name) || !firstColumnIs(stdout, seatProviderPrefix+name) {
			missing = append(missing, name)
		}
	}
	return missing, nil
}
