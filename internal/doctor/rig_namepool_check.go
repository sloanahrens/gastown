package doctor

// RigNamepoolCheck reports rigs that lack a polecat name list or name limit.
type RigNamepoolCheck struct {
	BaseCheck

	reader rigConfigReader // reads the check makes; a nil field is the real read
}

// NewRigNamepoolCheck creates the rig namepool check.
func NewRigNamepoolCheck() *RigNamepoolCheck {
	return &RigNamepoolCheck{BaseCheck: BaseCheck{
		CheckName:        "rig-namepool",
		CheckDescription: "Check every unparked rig sets its polecat name list and name limit",
		CheckCategory:    CategoryConfig,
	}}
}

// Run reports namepool findings: problems are an error, warnings alone a warning.
func (c *RigNamepoolCheck) Run(ctx *CheckContext) *CheckResult {
	problems, warnings := namepoolFindings(ctx.TownRoot, c.reader.withDefaults())
	const hint = "Set it with gt rig settings set <rig> namepool.max_before_numbering <n> (gastown 24, devops 16, other rigs 12) and give the rig its own theme (/onboard-repo section 4). This check only reads."
	res := &CheckResult{Name: c.Name(), Status: StatusOK, Message: "Every rig has a namepool style and max_before_numbering"}
	if len(problems) > 0 {
		res.Status, res.Message, res.Details, res.FixHint = StatusError, "Rigs lack namepool settings", append(problems, warnings...), hint
	} else if len(warnings) > 0 {
		res.Status, res.Message, res.Details, res.FixHint = StatusWarning, "Some rigs were not checked", warnings, hint
	}
	return res
}
