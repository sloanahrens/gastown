package daemon

import (
	"context"
	"errors"
	"time"

	"github.com/steveyegge/gastown/internal/beadsql"
	"github.com/steveyegge/gastown/internal/doltbackup"
)

const maintenanceBackupCountsTimeout = time.Minute // bounds one database's row-count read.

// doltBackupCounts reads db's issue and event row counts for the backup manifest.
func (d *Daemon) doltBackupCounts(ctx context.Context, db string) (counts doltbackup.RowCounts, err error) {
	query, err := beadsql.BackupRowCounts(db).Inline()
	if err != nil {
		return counts, err
	}
	ctx, cancel := context.WithTimeout(ctx, maintenanceBackupCountsTimeout)
	defer cancel()
	conn, err := d.maintenance().countsOpenDB(d.maintenanceDSN(db, maintenanceBackupCountsTimeout))
	if err != nil {
		return counts, err
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	rows, err := conn.QueryContext(ctx, query)
	if err == nil {
		defer rows.Close()
		if rows.Next() {
			err = rows.Scan(&counts.Issues, &counts.Events)
		} else if err = rows.Err(); err == nil {
			err = errors.New("backup row counts: query returned no row")
		}
	}
	return counts, err
}
