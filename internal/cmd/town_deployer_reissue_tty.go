package cmd

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/steveyegge/gastown/internal/deployerreissue"
)

// acceptedByPassword returns a Confirm that prints summary to out and approves it without reading: the sudo password entered at the start of the run is the approval.
func acceptedByPassword(out io.Writer) deployerreissue.Confirm {
	return func(summary string) (bool, error) {
		_, err := fmt.Fprintf(out, "%s\nApproved by the sudo password entered at the start of this run.\n", summary)
		return err == nil, err
	}
}

// realFreshPassword runs deployerreissue.FreshPassword with sudo on the controlling terminal, so sudo prompts for the password there.
func realFreshPassword() (func(), error) {
	return deployerreissue.FreshPassword(func(argv []string) error {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		return cmd.Run()
	})
}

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
