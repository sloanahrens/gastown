package cloudledger

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// WriteOffDir replaces dir with an empty <app>.off marker for each app, the
// shape the devops cloud check reads: only a marker's existence counts.
func WriteOffDir(dir string, apps []string) error {
	// Refuse every bad name before dir is replaced, so a refused call leaves
	// the old markers: the marker path is joined from the name.
	for _, app := range apps {
		if app == "" || strings.HasPrefix(app, ".") || strings.ContainsAny(app, `/\`) {
			return fmt.Errorf("%w: %q", ErrInvalidApp, app)
		}
	}
	if err := replaceDir(dir); err != nil {
		return err
	}
	for _, app := range apps {
		if err := os.WriteFile(filepath.Join(dir, app+".off"), nil, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// replaceDir removes dir and makes it again, so no marker from an earlier call
// survives; the two steps share one error return.
func replaceDir(dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return os.Mkdir(dir, 0o755)
}
