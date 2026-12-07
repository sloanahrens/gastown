package daemon

import "context"

// librarySeedBlockedKey is the attention item key of library seeding that is
// configured but cannot run. It is one key for the town, not a claim's.
const librarySeedBlockedKey = "library-seed:blocked"

// reportLibrarySeedBlocked raises one item, with a log line, when a sandbox
// profile sets cache_libraries but the disk_maintenance patrol is off or not in
// apply mode, and clears it once the seed can run. runDiskMaintenance calls it
// at most once per cache trim interval, patrol on or off, and only when it has
// something to say or the item is open to clear. A profile read that fails is
// logged and changes no item: an unanswered read is not a town that seeds
// nothing. A failed send is logged. It is the only writer of
// librarySeedBlockedKey.
func (d *Daemon) reportLibrarySeedBlocked(ctx context.Context) {
	profiles, err := d.diskMaintenanceSeams().sandboxes()
	if err != nil {
		d.cacheTrimLogf("disk_maintenance: the sandbox profiles could not be read: %v; library seeding not judged", err)
		return
	}
	mode, err := diskMaintenanceMode(d.patrol())
	if err != nil {
		mode = "invalid"
	}
	blocked := librarySeedBlocked(profiles, d.isPatrolActive("disk_maintenance"), mode)
	if blocked == "" {
		d.cacheTrimClearAlert(ctx, librarySeedBlockedKey, "the sandbox cache libraries can be seeded")
		return
	}
	d.cacheTrimLogf("disk_maintenance: %s", blocked)
	d.cacheTrimNoOp.markAlertOpen(librarySeedBlockedKey) // marked before the send, as librarySeedPass does
	if err := d.escalateAlertSeverityCtx(ctx, cacheTrimAlertSeverity, librarySeedBlockedKey, "cache_trim", blocked); err != nil {
		d.cacheTrimLogf("disk_maintenance: the alert for library seeding that cannot run was not sent: %v", err)
	}
}
