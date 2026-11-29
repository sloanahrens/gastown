package daemon

// rememberUnrecorded adds duties to the set of duties whose park could not be
// written (gt-h480gt).
func (d *Daemon) rememberUnrecorded(duties []string) {
	d.unrecordedMu.Lock()
	defer d.unrecordedMu.Unlock()
	if d.unrecordedDuties == nil {
		d.unrecordedDuties = make(map[string]bool, len(duties))
	}
	for _, duty := range duties {
		d.unrecordedDuties[duty] = true
	}
}

// unrecordedDuty answers whether duty is in that set (gt-h480gt).
func (d *Daemon) unrecordedDuty(duty string) bool {
	d.unrecordedMu.Lock()
	defer d.unrecordedMu.Unlock()
	return d.unrecordedDuties[duty]
}
