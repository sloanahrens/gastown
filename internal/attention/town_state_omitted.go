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
// keyed by name so each file is acked on its own (gt-hxe7ua). A second or later
// entry with the same name gets #2, #3 after the name in its key, in record order,
// so two withheld names never share one key; the summary names the file as given.
func TownStateOmittedItems(files []TownStateOmittedFile) []Item {
	var items []Item
	seen := map[string]int{}
	for _, f := range files {
		if strings.HasPrefix(path.Clean(f.Name), townStateUsageDir) {
			continue
		}
		seen[f.Name]++
		key := f.Name
		if n := seen[f.Name]; n > 1 {
			key = fmt.Sprintf("%s#%d", f.Name, n)
		}
		items = append(items, Item{Key: RuleTownStateOmitted + ":" + key, Kind: KindTownStateOmitted, Severity: SeverityMedium,
			Summary: fmt.Sprintf("the nightly town-state backup left out %s (rules: %s)", f.Name, f.Rules)})
	}
	return items
}
