package daemon

// imageBuildCollect collects one image rig's finished images runs, for example
// imagelog.Collect bound to that rig's Forgejo reads and ledger.
type imageBuildCollect func(rig string) error

// collectImageBuildRecords runs collect once for each of rigs, in order. A rig
// whose collect fails does not stop the next one, and each failure is logged as
// one line naming the rig: the daemon tick has no caller to return it to. A nil
// collect is logged and no rig is tried, so the gap shows in the log.
func (d *Daemon) collectImageBuildRecords(rigs []string, collect imageBuildCollect) {
	if collect == nil {
		d.logger.Println("image build records: no collector, no rig recorded")
		return
	}
	for _, rig := range rigs {
		if err := collect(rig); err != nil {
			d.logger.Printf("image build records: image rig %s: %v", rig, err)
		}
	}
}
