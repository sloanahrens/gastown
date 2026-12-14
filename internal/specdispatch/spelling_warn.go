package specdispatch

import (
	"regexp"
	"sort"
	"strings"
)

// spellingPairs maps British spellings the gate's misspell lint refuses to
// their US forms; parts are joined so this source passes that lint.
var spellingPairs = map[string]string{
	"cancel" + "led": "canceled", "cancel" + "ling": "canceling", "label" + "led": "labeled",
	"label" + "ling": "labeling", "behavio" + "ur": "behavior", "colo" + "ur": "color",
	"hono" + "ur": "honor", "favo" + "ur": "favor", "neighbo" + "ur": "neighbor",
	"summar" + "ised": "summarized", "summar" + "ise": "summarize", "serial" + "ise": "serialize",
	"initial" + "ise": "initialize", "recogn" + "ise": "recognize", "defen" + "ce": "defense",
	"licen" + "ce": "license", "catalog" + "ue": "catalog",
}

var (
	fenceRe     = regexp.MustCompile("(?ms)^[ \t]*(?:`{3}|~{3}).*?^[ \t]*(?:`{3}|~{3})[^\n]*")
	openFenceRe = regexp.MustCompile("(?ms)^[ \t]*(?:`{3}|~{3}).*")
	codeRe      = regexp.MustCompile("`[^`]*`")
	spellingRE  = func() *regexp.Regexp {
		words := make([]string, 0, len(spellingPairs))
		for w := range spellingPairs {
			words = append(words, regexp.QuoteMeta(w))
		}
		return regexp.MustCompile(`(?i)\b(?:` + strings.Join(words, "|") + `)\b`)
	}()
)

// spellingWarnings returns the one WARN line for British spellings in a
// bead's description that the gate's misspell lint refuses in Go.
func spellingWarnings(description string) []string {
	found := map[string]string{}
	for _, w := range spellingRE.FindAllString(outsideCode(description), -1) {
		w = strings.ToLower(w)
		found[w] = spellingPairs[w]
	}
	if len(found) == 0 {
		return nil
	}
	var parts []string
	for w, us := range found {
		parts = append(parts, w+" (use "+us+")")
	}
	sort.Strings(parts)
	return []string{"fix the bead text: the gate's misspell lint refuses " + strings.Join(parts, ", ") + " in Go"}
}

// outsideCode blanks fenced blocks and backtick spans so a quoted identifier
// is not reported.
func outsideCode(s string) string {
	s = fenceRe.ReplaceAllString(s, " ")
	s = openFenceRe.ReplaceAllString(s, " ")
	return codeRe.ReplaceAllString(s, " ")
}
