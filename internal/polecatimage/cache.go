package polecatimage

// OwnLock makes this run the plugin lock's owner for a trim, so a trim never
// overlaps a build.
//
// It answers why this run may not trim, "" when it may, rather than setting a
// field: the caller puts the answer straight into its log line, and a run that
// built already owns the lock while one that took it keeps it until Cleanup
// (gt-tpg0p.7).
func (r *Run) OwnLock() (string, error) {
	if !r.HaveLock {
		took, err := r.TakeLock()
		if err != nil {
			return "", err
		}
		if !took {
			return "another run holds the lock", nil
		}
		return "", nil
	}
	if !r.LockHeld() {
		return "the lock is another run's now", nil
	}
	return "", nil
}
