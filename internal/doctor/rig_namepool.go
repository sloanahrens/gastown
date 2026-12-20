package doctor

import (
	"errors"
	"fmt"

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
