package rig

import "github.com/steveyegge/gastown/internal/config"

// ReadRigDirectives reads SharedDirectiveName and AllRoles() directives (name to bytes)
// from the rig repo main at .gastown/directives/<name>.md via ReadRepoFile; absent names
// are left out, and a failed read returns its error and a nil map.
func ReadRigDirectives(open RepoFileOpener, townRoot, rigName string) (map[string][]byte, error) {
	names := append([]string{config.SharedDirectiveName}, config.AllRoles()...)
	directives := make(map[string][]byte, len(names))
	for _, name := range names {
		file, err := ReadRepoFile(open, townRoot, rigName, ".gastown/directives/"+name+".md")
		if err != nil {
			return nil, err
		}
		if file.Found {
			directives[name+".md"] = file.Data
		}
	}
	return directives, nil
}
