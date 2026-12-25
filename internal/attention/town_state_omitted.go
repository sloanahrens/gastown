package attention

import (
	"fmt"
	"path"
	"strings"
)

// townStateUsageDir holds seat transcripts, which quote made-up tokens most nights.
const townStateUsageDir = ".runtime/usage/"

// TownStateOmittedFile is one file the nightly town-state backup left out, and its rules.
type TownStateOmittedFile struct {
	Name  string `json:"name"`
	Rules string `json:"rules"`
}

// TownStateOmittedItems returns one medium item per file outside .runtime/usage/,
// keyed by name so each file is acked on its own (gt-hxe7ua).
func TownStateOmittedItems(files []TownStateOmittedFile) []Item {
	var items []Item
	for _, f := range files {
		if strings.HasPrefix(path.Clean(f.Name), townStateUsageDir) {
			continue
		}
		items = append(items, Item{Key: RuleTownStateOmitted + ":" + f.Name, Kind: KindTownStateOmitted, Severity: SeverityMedium,
			Summary: fmt.Sprintf("the nightly town-state backup left out %s (rules: %s)", f.Name, f.Rules)})
	}
	return items
}
