package daemon

// readSlungSeats reads every slung polecat of rig, so one call brings each
// seat's TURN END note onto its record. A list that fails is logged with the
// rig and the seats it could read are still read: one unreadable record hides
// that seat, not the rest (gt-kxk1f9). runPatrolScanOn calls it for each rig it
// covers, before the tick judges that rig's seats (gt-0e4kqg).
func (d *Daemon) readSlungSeats(env *patrolScanHost, rig string) {
	names, err := slungPolecats(env.town(), rig)
	if err != nil && d.logger != nil {
		d.logger.Printf("patrol_scan: %s: slung seats not listed: %v", rig, err)
	}
	for _, name := range names {
		d.readSlungSeat(env, rig, name)
	}
}
