package cmd

import (
	"errors"
	"strings"
	"testing"
)

// failingProbe reports each question it is asked, so a test whose input must
// never reach the probe fails when the code asks it anyway.
func failingProbe(t *testing.T) func(string) (bool, error) {
	t.Helper()
	return func(name string) (bool, error) {
		t.Errorf("the probe was asked about %q, although given is true", name)
		return false, nil
	}
}

// TestResolveSecretMountsGivenMountsListedNamesOnly: with given true a listed
// name is mounted and an unlisted one is not, in any order (gt-4x9phz).
func TestResolveSecretMountsGivenMountsListedNamesOnly(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                string
		listed              []string
		hm, deepseek, cloud bool
	}{
		{"nothing listed", nil, false, false, false},
		{"hm-config only", []string{"hm-config"}, true, false, false},
		{"deepseek-balance-key only", []string{"deepseek-balance-key"}, false, true, false},
		{"cloud-check-key only", []string{"cloud-check-key"}, false, false, true},
		{"hm-config and cloud-check-key", []string{"cloud-check-key", "hm-config"}, true, false, true},
		{"all three in reverse order", []string{"cloud-check-key", "deepseek-balance-key", "hm-config"}, true, true, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			hm, deepseek, cloud, err := resolveSecretMounts(tc.listed, true, nil)
			if err != nil {
				t.Fatalf("resolveSecretMounts(%q, true) error = %v, want nil", tc.listed, err)
			}
			if hm != tc.hm || deepseek != tc.deepseek || cloud != tc.cloud {
				t.Errorf("resolveSecretMounts(%q, true) = hm %t, deepseek %t, cloud %t; want hm %t, deepseek %t, cloud %t",
					tc.listed, hm, deepseek, cloud, tc.hm, tc.deepseek, tc.cloud)
			}
		})
	}
}

// TestResolveSecretMountsGivenNeverProbes: with given true the probe is not
// asked about any name, whatever the list holds.
func TestResolveSecretMountsGivenNeverProbes(t *testing.T) {
	t.Parallel()
	lists := [][]string{
		nil,
		{"hm-config"},
		{"hm-config", "deepseek-balance-key", "cloud-check-key"},
	}
	for _, listed := range lists {
		if _, _, _, err := resolveSecretMounts(listed, true, failingProbe(t)); err != nil {
			t.Errorf("resolveSecretMounts(%q, true) error = %v, want nil", listed, err)
		}
	}
}

// TestResolveSecretMountsGivenRefusesUnknownOrDuplicate: with given true a name
// that is not one of the three, or a name listed twice, is an error naming it,
// and no name is mounted.
func TestResolveSecretMountsGivenRefusesUnknownOrDuplicate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		listed []string
		bad    string
	}{
		{"a name that is not one of the three", []string{"bogus"}, "bogus"},
		{"a name in the wrong case", []string{"HM-CONFIG"}, "HM-CONFIG"},
		{"a name with a trailing space", []string{"hm-config "}, "hm-config "},
		{"an unknown name after a valid one", []string{"hm-config", "cloud-key"}, "cloud-key"},
		{"one name listed twice", []string{"hm-config", "hm-config"}, "hm-config"},
		{"a repeat after other names", []string{"cloud-check-key", "deepseek-balance-key", "cloud-check-key"}, "cloud-check-key"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			hm, deepseek, cloud, err := resolveSecretMounts(tc.listed, true, nil)
			if err == nil || !strings.Contains(err.Error(), `"`+tc.bad+`"`) {
				t.Fatalf("resolveSecretMounts(%q, true) error = %v, want an error naming %q", tc.listed, err, tc.bad)
			}
			if hm || deepseek || cloud {
				t.Errorf("resolveSecretMounts(%q, true) on error = hm %t, deepseek %t, cloud %t; want all false", tc.listed, hm, deepseek, cloud)
			}
		})
	}
}

// TestResolveSecretMountsGivenFalseTakesTheProbeAnswers: with given false each
// name's answer is the probe's for that name, and the listed names are ignored.
func TestResolveSecretMountsGivenFalseTakesTheProbeAnswers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                string
		listed              []string
		answers             map[string]bool
		hm, deepseek, cloud bool
	}{
		{"no name answers yes", nil, map[string]bool{}, false, false, false},
		{"hm-config answers yes", nil, map[string]bool{"hm-config": true}, true, false, false},
		{"deepseek-balance-key answers yes", nil, map[string]bool{"deepseek-balance-key": true}, false, true, false},
		{"cloud-check-key answers yes", nil, map[string]bool{"cloud-check-key": true}, false, false, true},
		{"all three answer yes", nil, map[string]bool{"hm-config": true, "deepseek-balance-key": true, "cloud-check-key": true}, true, true, true},
		{"listed names do not override the probe", []string{"cloud-check-key"}, map[string]bool{"hm-config": true}, true, false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			probe := func(name string) (bool, error) { return tc.answers[name], nil }
			hm, deepseek, cloud, err := resolveSecretMounts(tc.listed, false, probe)
			if err != nil {
				t.Fatalf("resolveSecretMounts(%q, false) error = %v, want nil", tc.listed, err)
			}
			if hm != tc.hm || deepseek != tc.deepseek || cloud != tc.cloud {
				t.Errorf("resolveSecretMounts(%q, false) = hm %t, deepseek %t, cloud %t; want hm %t, deepseek %t, cloud %t",
					tc.listed, hm, deepseek, cloud, tc.hm, tc.deepseek, tc.cloud)
			}
		})
	}
}

// TestResolveSecretMountsGivenFalseReturnsAProbeError: with given false a probe
// error for any one of the three names is returned, and no name is mounted.
func TestResolveSecretMountsGivenFalseReturnsAProbeError(t *testing.T) {
	t.Parallel()
	errUnreadable := errors.New("the key file cannot be read")
	for _, failing := range []string{"hm-config", "deepseek-balance-key", "cloud-check-key"} {
		t.Run(failing, func(t *testing.T) {
			t.Parallel()
			probe := func(name string) (bool, error) {
				if name == failing {
					return false, errUnreadable
				}
				return true, nil
			}
			hm, deepseek, cloud, err := resolveSecretMounts(nil, false, probe)
			if !errors.Is(err, errUnreadable) {
				t.Fatalf("resolveSecretMounts(nil, false) error = %v, want the probe error for %q", err, failing)
			}
			if hm || deepseek || cloud {
				t.Errorf("resolveSecretMounts(nil, false) on a probe error = hm %t, deepseek %t, cloud %t; want all false", hm, deepseek, cloud)
			}
		})
	}
}

// TestResolveSecretMountsGivenFalseNeedsAProbe: with given false and no probe
// there is no answer to read, so the call is an error and no name is mounted.
func TestResolveSecretMountsGivenFalseNeedsAProbe(t *testing.T) {
	t.Parallel()
	hm, deepseek, cloud, err := resolveSecretMounts([]string{"hm-config"}, false, nil)
	if err == nil {
		t.Fatal("resolveSecretMounts(_, false, nil) error = nil, want an error that no probe was given")
	}
	if hm || deepseek || cloud {
		t.Errorf("resolveSecretMounts(_, false, nil) = hm %t, deepseek %t, cloud %t; want all false", hm, deepseek, cloud)
	}
}
