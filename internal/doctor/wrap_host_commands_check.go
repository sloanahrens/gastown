package doctor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/gtwrap"
)

// WrapHostCommandsCheck reports the gt host commands a wrapper config omits; each runs in the daemon pod instead of on the Mac.
type WrapHostCommandsCheck struct {
	BaseCheck
	// listed answers the command paths the wrapper config lists; nil is a warning, never a pass.
	listed func() ([]string, error)
}

// errNoWrapConfig is the pod case: no wrapper config exists, so the check passes.
var errNoWrapConfig = errors.New("there is no wrapper config")

// NewWrapHostCommandsCheck creates the check over <home>/.config/gt/wrap.json.
func NewWrapHostCommandsCheck(home string) *WrapHostCommandsCheck {
	path := filepath.Join(home, ".config", "gt", "wrap.json")
	return &WrapHostCommandsCheck{
		BaseCheck: BaseCheck{CheckName: "wrap-host-commands", CheckDescription: "Report gt host commands the wrapper config omits", CheckCategory: CategoryConfig},
		listed: func() ([]string, error) {
			if home == "" {
				return nil, errors.New("the home directory is unset")
			}
			data, err := os.ReadFile(path)
			if errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("%w at %s", errNoWrapConfig, path)
			}
			var cfg struct {
				Native map[string]gtwrap.Native `json:"native"`
			}
			if err == nil {
				err = json.Unmarshal(data, &cfg)
			}
			if err != nil {
				return nil, fmt.Errorf("the wrapper config %s cannot be read or parsed", path)
			}
			return cfg.Native["gt"].Subcommands, nil
		},
	}
}

// Name returns the check name.
func (c *WrapHostCommandsCheck) Name() string { return "wrap-host-commands" }

// Run warns for each gt host command missing from listed; it changes nothing and has no fix.
func (c *WrapHostCommandsCheck) Run(ctx *CheckContext) *CheckResult {
	if c.listed == nil {
		return &CheckResult{Name: c.Name(), Status: StatusWarning, Message: "no wrapper command list source is wired"}
	}
	listed, err := c.listed()
	if errors.Is(err, errNoWrapConfig) {
		return &CheckResult{Name: c.Name(), Status: StatusOK, Message: err.Error()}
	}
	if err != nil {
		return &CheckResult{Name: c.Name(), Status: StatusWarning, Message: fmt.Sprintf("the listed wrapper commands could not be read: %v", err)}
	}
	missing := gtwrap.MissingHostCommands(listed)
	if len(missing) == 0 {
		return &CheckResult{Name: c.Name(), Status: StatusOK, Message: "every gt host command is listed"}
	}
	return &CheckResult{Name: c.Name(), Status: StatusWarning, Message: fmt.Sprintf("%d gt host command(s) missing from the wrapper config", len(missing)), Details: missing}
}
