package attention

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// omDefaultRubricNames mirrors om's DefaultRubric (the om repo's config package);
// a third default criterion is added here in the same change that adds it there.
var omDefaultRubricNames = []string{"fail-open-branch", "alarming-branch"}

// OMRubricRead is one rig's .om.json: its raw bytes, or the read error.
type OMRubricRead struct {
	Raw []byte
	Err error
}

// OMRubricItems returns one low om-rubric item per rig, sorted by rig name, whose
// .om.json rubric omits a default criterion. No rubric key raises nothing, and so
// does a rubric naming every default. A failed read or invalid JSON raises an item
// saying it could not be read, never nothing.
func OMRubricItems(rigs map[string]OMRubricRead) []Item {
	var items []Item
	for _, rig := range slices.Sorted(maps.Keys(rigs)) {
		if it, ok := omRubricItem(rig, rigs[rig]); ok {
			items = append(items, it)
		}
	}
	return items
}

func omRubricItem(rig string, read OMRubricRead) (Item, bool) {
	it := Item{Key: RuleOMRubric + ":" + rig, Kind: KindOMRubric, Severity: SeverityLow, Rig: rig}
	var doc struct {
		Rubric *[]struct {
			Name string `json:"name"`
		} `json:"rubric"`
	}
	if read.Err != nil || json.Unmarshal(read.Raw, &doc) != nil {
		it.Summary = fmt.Sprintf("%s: .om.json could not be read; om's defaults there cannot be checked", rig)
		return it, true
	}
	if doc.Rubric == nil {
		return Item{}, false
	}
	named := map[string]bool{}
	for _, c := range *doc.Rubric {
		named[c.Name] = true
	}
	omitted := slices.DeleteFunc(slices.Clone(omDefaultRubricNames), func(n string) bool { return named[n] })
	if len(omitted) == 0 {
		return Item{}, false
	}
	it.Summary = fmt.Sprintf("%s: .om.json rubric omits %s; om does not grade these classes there", rig, strings.Join(omitted, ", "))
	return it, true
}
