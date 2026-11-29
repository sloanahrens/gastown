package squashrehearsal

import (
	"fmt"
	"net"
)

// BDEnv is the whole environment a rehearsal's bd child gets, so nothing
// inherited can point bd at the live server (gt-b1iwpa).
func BDEnv(t Target, workspace string) ([]string, error) {
	host, port, err := net.SplitHostPort(t.Addr)
	if err != nil {
		return nil, fmt.Errorf("target address %q is not host:port: %w", t.Addr, err)
	}
	return []string{
		"HOME=" + workspace,
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
		"BEADS_DIR=" + workspace + "/.beads",
		"BEADS_DOLT_SERVER_MODE=1",
		"BEADS_DOLT_SERVER_HOST=" + host,
		"BEADS_DOLT_SERVER_PORT=" + port,
		"BEADS_DOLT_PORT=" + port,
		"BEADS_DOLT_SERVER_DATABASE=" + t.Database,
		"BEADS_DOLT_SERVER_USER=root",
		"BEADS_DOLT_AUTO_START=0",
		"BD_NO_REMOTE_ADOPT=1",
		"BEADS_ACTOR=squash-rehearsal",
		"BD_ACTOR=squash-rehearsal",
	}, nil
}
