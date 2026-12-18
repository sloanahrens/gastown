package cmd

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"github.com/steveyegge/gastown/internal/deployerreissue"
)

// ttyConfirm returns a Confirm that prints summary to the controlling terminal
// opened by open and accepts only the exact answer yes.
func ttyConfirm(open func() (io.ReadWriteCloser, error)) deployerreissue.Confirm {
	return func(summary string) (bool, error) {
		tty, err := open()
		if err != nil {
			return false, fmt.Errorf("open the terminal: %w", err)
		}
		defer func() { _ = tty.Close() }()
		fmt.Fprintf(tty, "%s\nType yes to approve: ", summary)
		line, err := bufio.NewReader(tty).ReadString('\n')
		if err != nil && err != io.EOF {
			return false, fmt.Errorf("read the terminal: %w", err)
		}
		return strings.TrimSpace(line) == "yes", nil
	}
}
