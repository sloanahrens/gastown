package doltsquash

// GCFullStatement is the full Dolt gc at archive level 0, the statement the
// daemon's maintenance gc sends and the squash rehearsal will send.
//
// Archive level 0 makes the gc write no archive files. Measured under gt-k3u2e
// on restored backups: the gc with archive compression on peaks at 22.6 GiB,
// and with this statement at 7.1 GiB in the same time, for an old generation
// about 30% larger. A manual call writes archive files unless it passes this,
// whatever the server config says.
const GCFullStatement = "CALL dolt_gc('--full', '--archive-level=0')"
