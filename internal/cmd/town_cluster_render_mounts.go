package cmd

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// The three optional Secrets the daemon render may mount, by the names the
// render's mount list uses for them.
const (
	secretMountHMConfig   = "hm-config"            //nolint:gosec // G101: the Secret's name, not a credential.
	secretMountDeepSeek   = "deepseek-balance-key" //nolint:gosec // G101: the Secret's name, not a credential.
	secretMountCloudCheck = "cloud-check-key"      //nolint:gosec // G101: the Secret's name, not a credential.
)

// resolveSecretMounts decides which of the three optional Secrets the daemon
// render mounts, and returns the answers for hm-config, deepseek-balance-key
// and cloud-check-key in that order.
//
// When given is true, listed is the mount list: each name in it is mounted and
// no other is, probe is never called, and a name that is not one of the three
// or that is listed twice is an error. When given is false, listed is ignored
// and each name's answer is probe(name); a probe error is returned, and a nil
// probe is an error because no answer can be read. Every error returns false
// for all three answers.
func resolveSecretMounts(listed []string, given bool, probe func(name string) (bool, error)) (hm, deepseek, cloud bool, err error) {
	names := []string{secretMountHMConfig, secretMountDeepSeek, secretMountCloudCheck}
	if !given {
		if probe == nil {
			return false, false, false, errors.New("no probe was given for the optional Secret mounts, so the render cannot tell which to mount")
		}
		var answers [3]bool
		for i, name := range names {
			mounted, probeErr := probe(name)
			if probeErr != nil {
				return false, false, false, fmt.Errorf("the probe of the %q Secret failed, so the render cannot tell whether to mount it: %w", name, probeErr)
			}
			answers[i] = mounted
		}
		return answers[0], answers[1], answers[2], nil
	}
	for i, name := range listed {
		if !slices.Contains(names, name) {
			return false, false, false, fmt.Errorf("the mounted Secret %q is not one of %s", name, strings.Join(names, ", "))
		}
		if slices.Contains(listed[:i], name) {
			return false, false, false, fmt.Errorf("the mounted Secret %q is listed more than once", name)
		}
	}
	return slices.Contains(listed, secretMountHMConfig),
		slices.Contains(listed, secretMountDeepSeek),
		slices.Contains(listed, secretMountCloudCheck),
		nil
}
