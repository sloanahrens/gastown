package doltserver

import "fmt"

// RefuseUnreachableDocker returns nil without dolt.external_container or when
// Docker answers, else the host docker command for verb, unwrapped (gt-rva8by).
func (h *host) RefuseUnreachableDocker(townRoot, verb string) error {
	name, err := h.DefaultConfig(townRoot).ExternalContainerSetting()
	if err != nil {
		return err
	}
	if name == "" {
		return nil
	}
	if _, err := h.probe("docker", "version", "--format", "{{.Server.Version}}"); err == nil {
		return nil
	}
	return fmt.Errorf("gt dolt %s: the server runs in container %s on the host and this gt has no docker socket; on the Mac run: docker %s %s", verb, name, verb, name)
}

// RefuseUnreachableDocker is (*host).RefuseUnreachableDocker on the real machine.
func RefuseUnreachableDocker(townRoot, verb string) error {
	return std.RefuseUnreachableDocker(townRoot, verb)
}
