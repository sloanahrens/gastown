// gt is the Gas Town CLI for managing multi-agent workspaces.
package main

import (
	"os"
	"path/filepath"
	// The gt binary carries its own time zone database. The daemon container's
	// base image has no /usr/share/zoneinfo, and a zone name in the town's
	// settings (polecat_pool.timezone) then stopped the daemon at boot.
	_ "time/tzdata"

	"github.com/steveyegge/gastown/internal/cmd"
	"github.com/steveyegge/gastown/internal/openshellhome"
)

func main() {
	// The daemon image installs gt as /usr/local/bin/openshell, in front of the
	// real CLI, so every openshell call gets a writable config folder.
	if filepath.Base(os.Args[0]) == "openshell" {
		os.Exit(openshellhome.Run(os.Args[1:]))
	}
	cmd.RegisterTrackerOpener()
	os.Exit(cmd.Execute())
}
