package doctor

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/gtwrap"
)

// WrapHostCommandsCheck reports the gt host commands a wrapper config omits; each runs in the daemon pod instead of on the Mac.
type WrapHostCommandsCheck struct {
	BaseCheck
	// listed answers the command paths the wrapper config lists; nil is a warning, never a pass.
	listed func() ([]string, error)
}

// Name returns the check name.
func (c *WrapHostCommandsCheck) Name() string { return "wrap-host-commands" }

// Run warns for each gt host command missing from listed; it changes nothing and has no fix.
func (c *WrapHostCommandsCheck) Run(ctx *CheckContext) *CheckResult {
	if c.listed == nil {
		return &CheckResult{Name: c.Name(), Status: StatusWarning, Message: "no wrapper command list source is wired"}
	}
	listed, err := c.listed()
	if err != nil {
		return &CheckResult{Name: c.Name(), Status: StatusWarning, Message: fmt.Sprintf("the listed wrapper commands could not be read: %v", err)}
	}
	missing := gtwrap.MissingHostCommands(listed)
	if len(missing) == 0 {
		return &CheckResult{Name: c.Name(), Status: StatusOK, Message: "every gt host command is listed"}
	}
	return &CheckResult{Name: c.Name(), Status: StatusWarning, Message: fmt.Sprintf("%d gt host command(s) missing from the wrapper config", len(missing)), Details: missing}
}
