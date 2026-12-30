package daemon

// holdDuties stores a copy of duties as the duties the running reconciler
// cycle was started for, so a later takeHeldDuties answers them once.
func (d *Daemon) holdDuties(duties []string) {
	d.unrecordedMu.Lock()
	defer d.unrecordedMu.Unlock()
	d.heldDuties = append([]string(nil), duties...)
}

// takeHeldDuties answers the held duties and clears them, so a second call
// answers nothing.
func (d *Daemon) takeHeldDuties() []string {
	d.unrecordedMu.Lock()
	defer d.unrecordedMu.Unlock()
	held := d.heldDuties
	d.heldDuties = nil
	return held
}
