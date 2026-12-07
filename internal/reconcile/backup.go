package reconcile

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"time"
)

// backupDateLayout is the daemon's dated backup directory name, <root>/<date>/<database>.
const backupDateLayout = "2006-01-02"

// BackupLastGood returns the modification time of the newest complete backup night under root: the newest directory named YYYY-MM-DD that holds a subdirectory for every database that existed when it was made. A database is required unless firstSeen puts its first sight after the night's modification time, so a nil map requires every database, and a night requiring none is not complete. It returns ErrNoResult when no such night exists or root does not exist.
func BackupLastGood(fsys fs.FS, root string, databases []string, firstSeen map[string]time.Time) (time.Time, error) {
	if len(databases) == 0 {
		return time.Time{}, errors.New("backup: no databases listed")
	}
	for _, db := range databases {
		if db != path.Base(db) || db == "." || db == ".." {
			return time.Time{}, fmt.Errorf("backup: %q is not a database name", db)
		}
	}
	entries, err := fs.ReadDir(fsys, root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return time.Time{}, ErrNoResult
		}
		return time.Time{}, fmt.Errorf("reading the backup root %s: %w", root, err)
	}
	var newest time.Time
	found := false
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		// A night is committed by renaming <date>.partial to <date>, so the
		// partial name fails this parse and only committed nights count.
		if _, err := time.Parse(backupDateLayout, entry.Name()); err != nil {
			continue
		}
		night := path.Join(root, entry.Name())
		info, err := entry.Info()
		if err != nil {
			return time.Time{}, fmt.Errorf("reading the backup night %s: %w", night, err)
		}
		complete, err := nightComplete(fsys, night, databases, firstSeen, info.ModTime())
		if err != nil {
			return time.Time{}, err
		}
		if !complete {
			continue
		}
		if !found || info.ModTime().After(newest) {
			newest, found = info.ModTime(), true
		}
	}
	if !found {
		return time.Time{}, ErrNoResult
	}
	return newest, nil
}

// nightComplete reports whether every database that existed when the night was
// made names a subdirectory in night; a night before any database existed is
// not complete.
func nightComplete(fsys fs.FS, night string, databases []string, firstSeen map[string]time.Time, made time.Time) (bool, error) {
	required := make([]string, 0, len(databases))
	for _, db := range databases {
		if requiredAt(firstSeen, db, made) {
			required = append(required, db)
		}
	}
	if len(required) == 0 {
		return false, nil
	}
	entries, err := fs.ReadDir(fsys, night)
	if err != nil {
		return false, fmt.Errorf("reading the backup night %s: %w", night, err)
	}
	held := make(map[string]bool, len(entries))
	for _, entry := range entries {
		held[entry.Name()] = entry.IsDir()
	}
	for _, db := range required {
		if !held[db] {
			return false, nil
		}
	}
	return true, nil
}

// requiredAt reports whether a night made at made needs db: false only when
// firstSeen puts db's first sight after made, so a database with no entry or
// the zero time is required.
func requiredAt(firstSeen map[string]time.Time, db string, made time.Time) bool {
	seen, ok := firstSeen[db]
	return !ok || !seen.After(made)
}
