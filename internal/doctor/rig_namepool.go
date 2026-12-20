package doctor

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/config"
)

// namepoolProblems judges a rig's namepool.style and
// namepool.max_before_numbering. A read error other than config.ErrNotFound
// is one line and the keys are not judged. ErrNotFound and a nil s count as
// both keys missing. Lines name the rig and key path, never a settings value.
func namepoolProblems(rig string, s *config.RigSettings, err error) []string {
	if err != nil && !errors.Is(err, config.ErrNotFound) {
		return []string{fmt.Sprintf("rig %s: settings cannot be read, namepool not checked", rig)}
	}
	var namepool *config.NamepoolConfig
	if err == nil && s != nil {
		namepool = s.Namepool
	}

	var problems []string
	if namepool == nil || namepool.Style == "" {
		problems = append(problems, fmt.Sprintf("rig %s: settings lack namepool.style", rig))
	}
	if namepool == nil || namepool.MaxBeforeNumbering == 0 {
		problems = append(problems, fmt.Sprintf("rig %s: settings lack namepool.max_before_numbering", rig))
	}
	return problems
}

// namepoolFindings walks the registered rigs and judges each unparked rig's
// namepool settings. A parked rig is skipped. A registry that cannot be read,
// a refused rig name and a park state that cannot be read are warnings, since
// those rigs are not checked. The caller fills rd with withDefaults.
func namepoolFindings(townRoot string, rd rigConfigReader) (problems, warnings []string) {
	rigs, err := rd.rigs(townRoot)
	if err != nil {
		return nil, []string{fmt.Sprintf("cannot read the rig registry: %v", err)}
	}
	for _, rig := range rigs {
		if !rigDirName(rig) {
			warnings = append(warnings, fmt.Sprintf("registry names %q, which is not a rig directory name; not checked", rig))
			continue
		}
		park, err := rd.park(townRoot, rig)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("rig %s: park state unreadable, not checked", rig))
			continue
		}
		if park != nil {
			continue
		}
		s, err := rd.settings(filepath.Join(townRoot, rig))
		problems = append(problems, namepoolProblems(rig, s, err)...)
	}
	return problems, warnings
}
