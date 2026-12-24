package cmd

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/doltserver"
)

// doltSQLMode is how gt dolt sql reaches the town's data.
type doltSQLMode int

const (
	// doltSQLModeUnknown is the refusal: the server state was not known.
	doltSQLModeUnknown doltSQLMode = iota
	// doltSQLClient connects the dolt sql client to the running server.
	doltSQLClient
	// doltSQLEmbedded opens an embedded shell on the first database directory.
	doltSQLEmbedded
)

// doltSQLModeFor picks how gt dolt sql reaches the data from IsRunning's
// answer. Embedded mode opens the local data directory, so it is refused when
// the server state is unknown (a live server may hold it, gt-p2pafd) or when
// the stopped server is remote or containerized rather than this host's (gt-aaxe8r).
func doltSQLModeFor(running bool, _ int, isRunningErr error, config *doltserver.Config) (doltSQLMode, error) {
	if isRunningErr != nil {
		return doltSQLModeUnknown, fmt.Errorf("Dolt server state unknown; not opening the data directory: %w", isRunningErr)
	}
	container, err := config.ExternalContainerSetting()
	if err != nil {
		return doltSQLModeUnknown, fmt.Errorf("reading dolt.external_container: %w", err)
	}
	if running {
		return doltSQLClient, nil
	}
	if config.IsRemote() || container != "" {
		return doltSQLModeUnknown, fmt.Errorf("Dolt server at %s is not running and this host does not run it; not opening the data directory in embedded mode", config.HostPort())
	}
	return doltSQLEmbedded, nil
}
