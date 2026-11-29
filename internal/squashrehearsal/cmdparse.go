package squashrehearsal

import (
	"fmt"
	"io"
)

// parseCommand parses a rehearsal's command line into a Config with stderr as
// ParseConfig's usage writer. A refused line writes its reason to stderr and
// returns false; a good line returns its config and true and writes nothing.
func parseCommand(args []string, stderr io.Writer) (Config, bool) {
	cfg, err := ParseConfig(args, stderr)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return Config{}, false
	}
	return cfg, true
}
