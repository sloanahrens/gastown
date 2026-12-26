package cmd

import (
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/steveyegge/gastown/internal/deployerreissue"
)

// acceptedByPassword returns a Confirm that prints summary to out and approves it without reading: the sudo password entered at the start of the run is the approval.
func acceptedByPassword(out io.Writer) deployerreissue.Confirm {
	return func(summary string) (bool, error) {
		_, err := fmt.Fprintf(out, "%s\nApproved by the sudo password entered at the start of this run.\n", summary)
		return err == nil, err
	}
}

// sudoRun runs sudo on the controlling terminal, refusing any argv whose first element is not /usr/bin/sudo.
func sudoRun(argv []string) error {
	if len(argv) == 0 || argv[0] != "/usr/bin/sudo" {
		return fmt.Errorf("refusing to run %q: the program must be /usr/bin/sudo", argv)
	}
	cmd := exec.Command("/usr/bin/sudo", argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// realFreshPassword runs deployerreissue.FreshPassword with sudo on the controlling terminal, so sudo prompts for the password there.
func realFreshPassword() (func(), error) { return deployerreissue.FreshPassword(sudoRun) }
