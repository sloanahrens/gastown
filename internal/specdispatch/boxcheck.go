package specdispatch

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
)

// acceptanceBoxField is the field an acceptance-box refusal names: the failure
// is one criterion, not a template section.
const acceptanceBoxField = "acceptance"

// boxPhrase is one phrase that makes an acceptance item a step only the
// overseer can run. An item naming one holds a polecat to a check its sandbox
// cannot make (gt-hgt9j.3).
type boxPhrase struct {
	// text is the phrase searched for and the phrase a refusal names.
	text string
	// re is the matcher when a plain substring is too loose; nil means text
	// is matched case-insensitively as a substring.
	re *regexp.Regexp
	// command reads re as a command invocation: a match a negation introduces
	// states the seat does not run it, so it is not a match (gt-o9jb9a).
	command bool
	// hint is the fix sentence the refusal ends with; empty keeps it out (gt-n9p12q).
	hint string
}

// makeTargetHint is the fix sentence for a make target that runs the whole
// lint, test or gate (gt-o9jb9a).
const makeTargetHint = "name the narrow go test -run or go vet command; the landing gate runs lint, test and gate after the seat submits, so they are not boxes"

// makeTargetEnd ends a make command: whitespace, the end of text, or punctuation
// (a closing backtick too: a box quotes the command as code, \x60 in the class).
// A hyphen or a letter continues the target, so make lint-tools is another target.
const makeTargetEnd = `(?:$|[\s.,;:!?()\[\]{}'"\x60])`

// makeNegations end a phrase that says the seat does not run the target; an
// occurrence one introduces is a statement, not a command (gt-o9jb9a).
var makeNegations = []string{"not run", "never run", "not to run"}

// makeTargetRe matches one make target, with any whitespace between it and the
// command. A negation before it is checked in makeCommandMatch (gt-o9jb9a).
func makeTargetRe(target string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)\bmake\s+` + regexp.QuoteMeta(target) + makeTargetEnd)
}

// toolNameRe matches a tool's name case-insensitively as its own word: not
// directly preceded or followed by a letter, a digit or a hyphen. A hyphen is
// in the excluded set too, so a hyphen-joined identifier built on the name,
// such as gt-docker, is a program a box may name, not the tool to run
// (gt-5422eb).
func toolNameRe(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9-])` + regexp.QuoteMeta(name) + `(?:$|[^A-Za-z0-9-])`)
}

// makeCommandMatch reports whether subject runs the target: one occurrence of
// re that the text before it does not negate.
func makeCommandMatch(re *regexp.Regexp, subject string) bool {
	for _, loc := range re.FindAllStringIndex(subject, -1) {
		before := strings.ToLower(strings.TrimRight(subject[:loc[0]], " \t\x60\"'"))
		negated := false
		for _, neg := range makeNegations {
			negated = negated || strings.HasSuffix(before, neg)
		}
		if !negated {
			return true
		}
	}
	return false
}

// acceptanceBoxPhrases are read in order, so an item naming two steps is
// refused for the first one listed. The list is closed: a phrase outside it is
// not this check's (gt-hgt9j.3).
var acceptanceBoxPhrases = []boxPhrase{
	{text: "make gate", re: makeTargetRe("gate"), command: true, hint: makeTargetHint},
	{text: "make lint", re: makeTargetRe("lint"), command: true, hint: makeTargetHint},
	{text: "make test", re: makeTargetRe("test"), command: true, hint: makeTargetHint},
	// Each tool name is matched as its own word, so a repository file named
	// for the tool (a dockerfile) and a hyphen-joined identifier built on the
	// name (gt-docker) are not the tool to run (gt-5422eb).
	{text: "docker", re: toolNameRe("docker")},
	{text: "kubectl", re: toolNameRe("kubectl")},
	{text: "colima", re: toolNameRe("colima")},
	{text: "live town"},
	{text: "the live"},
	{
		text: "gate's lint",
		// The class takes the typographic apostrophe (U+2019) a keyboard
		// writes for the possessive, not only the ASCII one (gt-8cwcen).
		re: regexp.MustCompile(`(?i)\bgate['\x{2019}]?s lint\b`),
		hint: "the landing worker runs the gate's lint after the seat submits, so leave it out " +
			"of the boxes; the seat's own check is the narrow go vet or go test -run command",
	},
	// The Gate command runs after the seat submits, so a box saying it passes is untickable (gt-gft3s0).
	{
		text: "gate command",
		re:   regexp.MustCompile(`(?i)\bgate\s+command\s+(?:exits?\s+0|passes|succeeds|is\s+green)\b`),
		hint: `the landing gate runs the Gate command after the seat submits, so it is not a box; tick the named tests, or write "(read it from the diff; the landing gate runs it)"`,
	},
}

// findingResolvedPrefix opens an acceptance item that names a finding. It is
// the prefix internal/land writes (findingResolved there); specdispatch cannot
// import land, so the text is repeated here.
const findingResolvedPrefix = "Finding resolved: "

// boxPathPattern is a source path inside an item: a separator token ending in a
// file extension with an optional line number, or a directory with a trailing
// slash, or a bare file name with an extension. A separator token with no
// extension, such as /usr/bin/kubectl, is a command and stays for the phrase
// search.
const boxPathPattern = `[\w.-]*/[\w./-]*(?:\.[A-Za-z]\w*(?::\d+)?|/)|[\w-]+\.[A-Za-z]\w*(?::\d+)?`

// boxTrailingPathRe is the "(path)" group that ends a finding item, where the
// finding names its source location.
var boxTrailingPathRe = regexp.MustCompile(`\s*\((?:` + boxPathPattern + `)\)$`)

// findingClauseBreaks are the characters that make a finding title more than one
// clause: a sentence or list stop, a clause separator, a shell marker, or a line
// break.
const findingClauseBreaks = ".;:`$\n"

// boxSubject is the part of item a phrase is searched in. An item opening with
// the finding prefix quotes the finding's title: when the title is one plain
// clause (no findingClauseBreaks character), a tool name in it or in the
// trailing "(path)" group is not an instruction, so the subject is empty. Any
// other finding item is searched whole, less its trailing group, so an
// instruction written as a second clause is refused, with or without a run
// verb. An item without the prefix is searched whole, paths included: it is
// written by a person, so a tool named anywhere in it, even inside a wrapper
// path such as ./bin/kubectl.sh, is an instruction and is refused.
//
// Accepted residual: an instruction written with no punctuation after the
// prefix reads as a plain title and is not detected. The title is free text
// from the finding, so no word list can tell it from an instruction (gt-7c84xe).
func boxSubject(item string) string {
	if !strings.HasPrefix(item, findingResolvedPrefix) {
		return item
	}
	title := item[len(findingResolvedPrefix):]
	if loc := boxTrailingPathRe.FindStringIndex(title); loc != nil {
		title = title[:loc[0]]
	}
	if !strings.ContainsAny(title, findingClauseBreaks) {
		return ""
	}
	return findingResolvedPrefix + title
}

// matches reports whether subject names the phrase.
func (p boxPhrase) matches(subject string) bool {
	if p.re == nil {
		return strings.Contains(strings.ToLower(subject), p.text)
	}
	if p.command {
		return makeCommandMatch(p.re, subject)
	}
	return p.re.MatchString(subject)
}

// acceptanceBoxPhrase returns the first phrase in the item's subject (see
// boxSubject), and false when the subject names none.
func acceptanceBoxPhrase(item string) (boxPhrase, bool) {
	subject := boxSubject(item)
	for _, phrase := range acceptanceBoxPhrases {
		if phrase.matches(subject) {
			return phrase, true
		}
	}
	return boxPhrase{}, false
}

// acceptanceBoxRefusal is the shape failure an acceptance text earns when one
// of its items names a step only the overseer can run: the first such item is
// refused with the phrase it matched, and the refusal says where the step
// belongs. The list is the field when it has one, else the description's
// acceptance section, so the field is the list a filer is held to (gt-hgt9j.3).
func acceptanceBoxRefusal(text string) (Refusal, bool) {
	for _, item := range acceptanceItemTexts(text) {
		phrase, ok := acceptanceBoxPhrase(item)
		if !ok {
			continue
		}
		reason := fmt.Sprintf("item %q names %q, a step a polecat cannot run; the overseer-run steps belong in the Gate, as owed by the overseer", firstLine(item), phrase.text)
		if phrase.hint != "" {
			reason += "; " + phrase.hint
		}
		return Refusal{Field: acceptanceBoxField, Reason: reason}, true
	}
	return Refusal{}, false
}

// nestedAcceptanceBoxRefusal is acceptanceBoxRefusal for the nested items the
// top-level scan skips. A sub-step under a criterion is a step the polecat runs
// too, so an offending one is refused the same way. The nested lines are
// rejoined unindented, so the one scan reads them and words the refusal
// (gt-hgt9j.3).
func nestedAcceptanceBoxRefusal(text string) (Refusal, bool) {
	var nested []string
	for _, item := range beads.AcceptanceItems(text) {
		if item.Nested {
			nested = append(nested, item.Line)
		}
	}
	return acceptanceBoxRefusal(strings.Join(nested, "\n"))
}
