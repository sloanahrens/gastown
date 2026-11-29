package daemon

import (
	"errors"
	"fmt"
)

// imageBuildCollect collects one image rig's finished images runs, for example
// imagelog.Collect bound to that rig's Forgejo reads and ledger.
type imageBuildCollect func(rig string) error

// collectImageBuildRecords runs collect once for each of rigs, in order. A rig
// whose collect fails does not stop the next one: every rig is tried, and each
// failure is wrapped with its rig name and the failures are joined. A nil
// collect is refused before any rig is tried.
func (d *Daemon) collectImageBuildRecords(rigs []string, collect imageBuildCollect) error {
	if collect == nil {
		return errors.New("daemon: image build records: no collector")
	}
	var errs []error
	for _, rig := range rigs {
		if err := collect(rig); err != nil {
			errs = append(errs, fmt.Errorf("image rig %s: %w", rig, err))
		}
	}
	return errors.Join(errs...)
}
