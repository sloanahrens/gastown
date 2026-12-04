package doltserver

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	configpkg "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/doltcred"
)

// townCredentialFileName is the town's Dolt credential file. It sits in the
// settings directory beside config.json, so a town that has no such file has no
// credential rather than a broken one.
const townCredentialFileName = "dolt-credentials"

// townCredentialPath is the credential file in the settings directory the loader reads.
func townCredentialPath(townRoot string) string {
	settingsDir := filepath.Dir(configpkg.TownSettingsPath(townRoot))
	return filepath.Join(settingsDir, townCredentialFileName)
}

// readTownCredential returns the Dolt credential held in the town's settings
// directory. An absent file is no credential: the zero Credential and a nil
// error. An unreadable, insecure or malformed file is an error that names the
// file and never a value; the password is not revealed here.
func readTownCredential(townRoot string) (doltcred.Credential, error) {
	return doltcred.Read(townCredentialPath(townRoot))
}

// TownCredentialUser returns the user the town's Dolt credential file names and
// whether that file is present; an absent file is not an error, and an unreadable
// file or one that names no user is an error that names the file.
func TownCredentialUser(townRoot string) (user string, present bool, err error) {
	path := townCredentialPath(townRoot)
	// Only a path with no entry is absent; any other Lstat error is judged by the read.
	if _, statErr := os.Lstat(path); errors.Is(statErr, fs.ErrNotExist) {
		return "", false, nil
	}
	loaded, err := readTownCredential(townRoot)
	if err != nil {
		return "", false, err
	}
	if loaded.User == "" {
		return "", false, fmt.Errorf("%s: the credential file names no user", path)
	}
	return loaded.User, true, nil
}
