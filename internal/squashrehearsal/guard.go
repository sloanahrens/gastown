// Package squashrehearsal rehearses the Dolt squash on a scratch copy of the data (gt-b1iwpa).
package squashrehearsal

import (
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
)

// liveDoltPort is the live server's port (doltserver.DefaultPort), inlined here
// so the package does not import the server manager.
const liveDoltPort = 3307

// Target is the Dolt endpoint a rehearsal dials.
type Target struct {
	Addr     string
	Database string
	Token    string
}

var (
	// databaseName and tokenValue are what a Dolt database name and the
	// rehearsal server's token may hold.
	databaseName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]*$`)
	tokenValue   = regexp.MustCompile(`^[a-z0-9]{8,32}$`)
)

// CheckTarget refuses a target that could be the live Dolt server before anything dials.
func CheckTarget(t Target) error {
	host, portText, err := net.SplitHostPort(t.Addr)
	if err != nil {
		return fmt.Errorf("target address %q is not host:port", t.Addr)
	}
	// Only the loopback literals pass: a resolved name could reach the live server.
	if host != "127.0.0.1" && host != "::1" {
		return fmt.Errorf("target address %q is not a loopback address", t.Addr)
	}
	// The port is digits only first: Atoi takes a leading sign, so "+3308" would
	// otherwise pass as a port.
	if strings.Trim(portText, "0123456789") != "" {
		return fmt.Errorf("target address %q has a port that is not all digits", t.Addr)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("target address %q is not a port from 1 to 65535", t.Addr)
	}
	if port == liveDoltPort {
		return fmt.Errorf("target address %q is the live server's port", t.Addr)
	}
	if !databaseName.MatchString(t.Database) {
		return fmt.Errorf("target database %q is not a database name", t.Database)
	}
	if !tokenValue.MatchString(t.Token) {
		// The token is not echoed: an error can reach a log.
		return fmt.Errorf("target token is not 8 to 32 lowercase letters or digits")
	}
	return nil
}
