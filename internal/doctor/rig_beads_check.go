package doctor

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/rig"
)

// RigBeadsCheck verifies that rig identity beads exist for all rigs.
// Rig identity beads track rig metadata like git URL, prefix, and operational state.
// They are created by gt rig add (see gt-zmznh) but may be missing for legacy rigs.
type RigBeadsCheck struct {
	FixableCheck
}

// NewRigBeadsCheck creates a new rig identity beads check.
func NewRigBeadsCheck() *RigBeadsCheck {
	return &RigBeadsCheck{
		FixableCheck: FixableCheck{
			BaseCheck: BaseCheck{
				CheckName:        "rig-beads-exist",
				CheckDescription: "Verify rig identity beads exist for all rigs",
				CheckCategory:    CategoryRig,
			},
		},
	}
}

// routeRigs builds the unique rigs the routes name, keeping only routes to a
// registered rig when the town registry lists any: a route to a bead store that
// is no rig (claude-beads) is neither checked nor fixed. A missing, empty or
// unreadable registry drops nothing, so a town whose registry is absent behaves
// as it always did (gt-2upol9).
func routeRigs(townRoot string, routes []beads.Route) map[string]struct {
	prefix    string
	beadsPath string
} {
	// An unreadable registry names no rig to keep.
	registered, err := registeredRigNames(townRoot)
	if err != nil {
		registered = nil
	}
	rigSet := make(map[string]struct {
		prefix    string
		beadsPath string
	})
	for _, r := range routes {
		rigName := strings.Split(r.Path, "/")[0]
		if rigName == "." {
			continue
		}
		if len(registered) > 0 && !slices.Contains(registered, rigName) {
			continue
		}
		if _, exists := rigSet[rigName]; !exists {
			rigSet[rigName] = struct {
				prefix    string
				beadsPath string
			}{
				prefix:    strings.TrimSuffix(r.Prefix, "-"),
				beadsPath: r.Path,
			}
		}
	}
	return rigSet
}

// Run checks if rig identity beads exist for all rigs.
func (c *RigBeadsCheck) Run(ctx *CheckContext) *CheckResult {
	// Load routes to get rig info
	townBeadsDir := filepath.Join(ctx.TownRoot, ".beads")
	routes, err := beads.LoadRoutes(townBeadsDir)
	if err != nil {
		return &CheckResult{
			Name:    c.Name(),
			Status:  StatusWarning,
			Message: "Could not load routes.jsonl",
		}
	}

	rigSet := routeRigs(ctx.TownRoot, routes)

	if len(rigSet) == 0 {
		return &CheckResult{
			Name:    c.Name(),
			Status:  StatusOK,
			Message: "No rigs to check",
		}
	}

	var missing []string
	var checked int

	// Check each rig for its identity bead
	for rigName, info := range rigSet {
		rigBeadsPath := filepath.Join(ctx.TownRoot, info.beadsPath)
		bd := ctx.beadsAt(rigBeadsPath)

		rigBeadID := beads.RigBeadIDWithPrefix(info.prefix, rigName)
		if _, err := bd.Show(rigBeadID); err != nil {
			missing = append(missing, rigBeadID)
		}
		checked++
	}

	if len(missing) == 0 {
		return &CheckResult{
			Name:    c.Name(),
			Status:  StatusOK,
			Message: fmt.Sprintf("All %d rig identity beads exist", checked),
		}
	}

	return &CheckResult{
		Name:    c.Name(),
		Status:  StatusError,
		Message: fmt.Sprintf("%d rig identity bead(s) missing", len(missing)),
		Details: missing,
		FixHint: "Run 'gt doctor fix rig-beads-exist' to create missing rig identity beads",
	}
}

// Fix creates missing rig identity beads.
func (c *RigBeadsCheck) Fix(ctx *CheckContext) error {
	// Load routes to get rig info
	townBeadsDir := filepath.Join(ctx.TownRoot, ".beads")
	routes, err := beads.LoadRoutes(townBeadsDir)
	if err != nil {
		return fmt.Errorf("loading routes.jsonl: %w", err)
	}

	rigSet := routeRigs(ctx.TownRoot, routes)

	if len(rigSet) == 0 {
		return nil // No rigs to process
	}

	// Create missing rig identity beads — collect errors instead of failing
	// on first so one broken rig doesn't block fixes for others.
	var errs []error
	for rigName, info := range rigSet {
		rigBeadsPath := filepath.Join(ctx.TownRoot, info.beadsPath)
		bd := ctx.beadsAt(rigBeadsPath)

		// Try to get git URL from rig config. A config.json that does not
		// decode is reported once and leaves gitURL empty, the fallback this
		// path always had (gt-8xk9k). The structured finding stays with
		// RigConfigSyncCheck; this warning is the generic, once-per-rig line.
		rigPath := filepath.Join(ctx.TownRoot, rigName)
		gitURL := ""
		cfg, cfgErr := rig.LoadRigConfigIfPresent(rigPath)
		if cfgErr != nil {
			rig.WarnRigConfigOnce(rigPath, cfgErr)
		}
		if cfg != nil {
			gitURL = cfg.GitURL
		}

		fields := &beads.RigFields{
			Repo:   gitURL,
			Prefix: info.prefix,
			State:  beads.RigStateActive,
		}

		rigBeadID := beads.RigBeadIDWithPrefix(info.prefix, rigName)
		if _, err := beads.EnsureRigBead(bd, rigName, fields); err != nil {
			errs = append(errs, fmt.Errorf("ensuring %s: %w", rigBeadID, err))
		}
	}

	return errors.Join(errs...)
}
