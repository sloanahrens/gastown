package daemon

// reconcilerStartable answers which of duties may start a cycle: in input
// order, those the duty record does not park and the daemon does not hold as
// unrecorded. A DutyParked error answers no duties and that error, never a
// duty read as not parked (gt-rcv1uo).
func (d *Daemon) reconcilerStartable(duties []string) ([]string, error) {
	var townRoot string
	if d.config != nil {
		townRoot = d.config.TownRoot
	}
	var startable []string
	for _, duty := range duties {
		parked, err := DutyParked(townRoot, duty)
		if err != nil {
			return nil, err
		}
		if parked != nil || d.unrecordedDuty(duty) {
			continue
		}
		startable = append(startable, duty)
	}
	return startable, nil
}
