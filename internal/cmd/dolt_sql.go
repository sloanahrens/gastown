package cmd

import "fmt"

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
// answer; an error refuses the embedded shell, since a live server may hold it (gt-p2pafd).
func doltSQLModeFor(running bool, _ int, isRunningErr error) (doltSQLMode, error) {
	if isRunningErr != nil {
		return doltSQLModeUnknown, fmt.Errorf("Dolt server state unknown; not opening the data directory: %w", isRunningErr)
	}
	if running {
		return doltSQLClient, nil
	}
	return doltSQLEmbedded, nil
}
