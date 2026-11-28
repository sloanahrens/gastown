package attention

import "fmt"

// WrapperReading is what the town knows about the build revision the Mac
// wrapper recorded, once the daemon has judged it (gt-rdzf9x).
type WrapperReading struct {
	Revision string // the recorded build revision, empty when no file records one
	Missing  bool   // the town's repository lacks the recorded commit
	Behind   int    // wrapper-source commits not in the recorded build
}

// staleWrapperFix is the remedy the cutover runbook names for an installed
// wrapper that is behind (docs/design/gt-in-container-cutover.md).
const staleWrapperFix = "fix: run gt-wrap install (docs/design/gt-in-container-cutover.md)"

// StaleWrapperItem returns the item for a wrapper the town cannot match to its
// build: no recorded revision, one that is not a commit id, one the town's
// repository lacks, or one behind its wrapper-source commits. The key never
// holds the count, so one installed wrapper raises one item however far main
// moves (gt-rdzf9x).
func StaleWrapperItem(r WrapperReading) (Item, bool) {
	if r.Revision == "" {
		return wrapperItem("stale-wrapper:unrecorded",
			"no wrapper revision is recorded, so the installed Mac wrapper cannot be judged; "+staleWrapperFix), true
	}
	if !isWrapperCommitID(r.Revision) {
		return wrapperItem("stale-wrapper:unstamped",
			"the recorded Mac wrapper revision is unstamped, so the installed wrapper cannot be judged; "+staleWrapperFix), true
	}
	short := r.Revision[:12]
	if r.Missing {
		return wrapperItem("stale-wrapper:"+short, fmt.Sprintf(
			"the recorded Mac wrapper commit %s is missing from the town's repository; %s", short, staleWrapperFix)), true
	}
	if r.Behind > 0 {
		return wrapperItem("stale-wrapper:"+short, fmt.Sprintf(
			"the Mac wrapper at %s is %d wrapper-source commits behind the town's build; %s",
			short, r.Behind, staleWrapperFix)), true
	}
	return Item{}, false
}

// wrapperItem is the medium item every stale-wrapper case raises.
func wrapperItem(key, summary string) Item {
	return Item{Key: key, Kind: KindStaleWrapper, Severity: SeverityMedium, Summary: summary}
}

// isWrapperCommitID reports whether s is 40 hexadecimal digits, the form a
// build stamps a wrapper's revision in.
func isWrapperCommitID(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case '0' <= c && c <= '9', 'a' <= c && c <= 'f', 'A' <= c && c <= 'F':
		default:
			return false
		}
	}
	return true
}
