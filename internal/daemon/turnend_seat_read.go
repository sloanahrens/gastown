package daemon

// readSlungSeat reads one slung polecat's agent record through env: AgentRecord
// ingests the TURN END note on the bead the seat was slung on, then logs where
// the record and the bead disagree. It acts on no seat and answers nothing, so
// a later pass can read every slung seat of a rig: a read that fails is logged
// with the rig, the seat and the error and the pass goes on.
func (d *Daemon) readSlungSeat(env *patrolScanHost, rig, name string) {
	if _, err := env.AgentRecord(rig, name); err != nil && d.logger != nil {
		d.logger.Printf("patrol_scan: %s/polecats/%s: turn end not read: %v", rig, name, err)
	}
}
