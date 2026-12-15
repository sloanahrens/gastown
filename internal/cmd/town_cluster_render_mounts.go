package cmd

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// The four optional Secrets the daemon render may mount, by the names the
// render's mount list uses for them.
const (
	secretMountHMConfig     = "hm-config"            //nolint:gosec // G101: the Secret's name, not a credential.
	secretMountDeepSeek     = "deepseek-balance-key" //nolint:gosec // G101: the Secret's name, not a credential.
	secretMountCloudCheck   = "cloud-check-key"      //nolint:gosec // G101: the Secret's name, not a credential.
	secretMountSMTPPassword = "smtp-password"        //nolint:gosec // G101: the Secret's name, not a credential.
)

// resolveSecretMounts decides which of the four optional Secrets the daemon
// render mounts, and returns the answers for hm-config, deepseek-balance-key,
// cloud-check-key and smtp-password in that order.
//
// When given is true, listed is the mount list: each name in it is mounted and
// no other is, probe is never called, and a name that is not one of the four
// or that is listed twice is an error. When given is false, listed is ignored
// and each name's answer is probe(name), asked cloud-check-key first, then
// deepseek-balance-key, then hm-config, then smtp-password. The first three keep
// the order the render read the host in before the mounts went through one
// function, so an unreadable config directory is refused naming the cloud check
// key as it was before. A probe error is returned, and a nil probe is an error
// because no answer can be read. Every error returns false for all four answers.
func resolveSecretMounts(listed []string, given bool, probe func(name string) (bool, error)) (hm, deepseek, cloud, smtp bool, err error) {
	names := []string{secretMountHMConfig, secretMountDeepSeek, secretMountCloudCheck, secretMountSMTPPassword}
	if !given {
		if probe == nil {
			return false, false, false, false, errors.New("no probe was given for the optional Secret mounts, so the render cannot tell which to mount")
		}
		probeOrder := []string{secretMountCloudCheck, secretMountDeepSeek, secretMountHMConfig, secretMountSMTPPassword}
		answers := make(map[string]bool, len(probeOrder))
		for _, name := range probeOrder {
			mounted, probeErr := probe(name)
			if probeErr != nil {
				return false, false, false, false, fmt.Errorf("the probe of the %q Secret failed, so the render cannot tell whether to mount it: %w", name, probeErr)
			}
			answers[name] = mounted
		}
		return answers[secretMountHMConfig], answers[secretMountDeepSeek], answers[secretMountCloudCheck], answers[secretMountSMTPPassword], nil
	}
	for i, name := range listed {
		if !slices.Contains(names, name) {
			return false, false, false, false, fmt.Errorf("the mounted Secret %q is not one of %s", name, strings.Join(names, ", "))
		}
		if slices.Contains(listed[:i], name) {
			return false, false, false, false, fmt.Errorf("the mounted Secret %q is listed more than once", name)
		}
	}
	return slices.Contains(listed, secretMountHMConfig),
		slices.Contains(listed, secretMountDeepSeek),
		slices.Contains(listed, secretMountCloudCheck),
		slices.Contains(listed, secretMountSMTPPassword),
		nil
}
