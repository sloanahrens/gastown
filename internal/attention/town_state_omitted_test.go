package attention

import (
	"slices"
	"testing"
)

// TestTownStateOmittedItems pins one medium item per file outside .runtime/usage/,
// keyed by name; a usage name and no list raise nothing (gt-hxe7ua).
func TestTownStateOmittedItems(t *testing.T) {
	t.Parallel()
	one := func(name string) []Item {
		return []Item{{Key: RuleTownStateOmitted + ":" + name, Kind: KindTownStateOmitted, Severity: SeverityMedium,
			Summary: "the nightly town-state backup left out " + name + " (rules: size-cap)"}}
	}
	for _, tt := range []struct {
		name  string
		files []TownStateOmittedFile
		want  []Item
	}{
		{"a file outside usage", []TownStateOmittedFile{{Name: "settings/config.json", Rules: "size-cap"}}, one("settings/config.json")},
		{"a name that only shares the usage prefix", []TownStateOmittedFile{{Name: ".runtime/usage-notes/x.json", Rules: "size-cap"}}, one(".runtime/usage-notes/x.json")},
		{"two entries with the same name", []TownStateOmittedFile{{Name: "settings/config.json", Rules: "size-cap"}, {Name: "settings/config.json", Rules: "size-cap"}},
			append(one("settings/config.json"), Item{Key: RuleTownStateOmitted + ":settings/config.json#2", Kind: KindTownStateOmitted, Severity: SeverityMedium,
				Summary: "the nightly town-state backup left out settings/config.json (rules: size-cap)"})},
		{"a usage name", []TownStateOmittedFile{{Name: ".runtime/usage/seat-7.jsonl", Rules: "size-cap"}}, nil},
		{"a usage name with a leading dot segment", []TownStateOmittedFile{{Name: "./.runtime/usage/seat-7.jsonl", Rules: "size-cap"}}, nil},
		{"a partly backed up file", []TownStateOmittedFile{{Name: "ledger.jsonl", Rules: "value:shape; 1 of 3 lines left out"}},
			[]Item{{Key: RuleTownStateOmitted + ":ledger.jsonl", Kind: KindTownStateOmitted, Severity: SeverityMedium,
				Summary: "the nightly town-state backup left out 1 of 3 lines of ledger.jsonl (rules: value:shape)"}}},
		{"rules ending in the words with no semicolon", []TownStateOmittedFile{{Name: "ledger.jsonl", Rules: "1 of 3 lines left out"}},
			[]Item{{Key: RuleTownStateOmitted + ":ledger.jsonl", Kind: KindTownStateOmitted, Severity: SeverityMedium,
				Summary: "the nightly town-state backup left out ledger.jsonl (rules: 1 of 3 lines left out)"}}},
		{"rules with two semicolons split at the last", []TownStateOmittedFile{{Name: "ledger.jsonl", Rules: "value:shape; secret:cap; 2 of 4 lines left out"}},
			[]Item{{Key: RuleTownStateOmitted + ":ledger.jsonl", Kind: KindTownStateOmitted, Severity: SeverityMedium,
				Summary: "the nightly town-state backup left out 2 of 4 lines of ledger.jsonl (rules: value:shape; secret:cap)"}}},
		{"no list", nil, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := TownStateOmittedItems(tt.files); !slices.Equal(got, tt.want) {
				t.Fatalf("TownStateOmittedItems = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestTownStateOmittedKindIsRegistered pins the rule's flags to the forgejo
// backup's and its owner to the overseer (gt-hxe7ua).
func TestTownStateOmittedKindIsRegistered(t *testing.T) {
	t.Parallel()
	f, ok := Flags(RuleTownStateOmitted)
	want, _ := Flags(RuleHostForgejoBackup)
	if !slices.Contains(Kinds(), KindTownStateOmitted) || RuleFor(Item{Kind: KindTownStateOmitted}) != RuleTownStateOmitted || !ok || f != want || RuleOwner(RuleTownStateOmitted) != OwnerOverseer {
		t.Errorf("%s: Kinds, RuleFor, Flags or RuleOwner is not registered as the forgejo backup's", RuleTownStateOmitted)
	}
}
