package land

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/steveyegge/gastown/internal/git"
)

// RangeCheck inspects the commits a landing would bring onto the target
// (base..head in g) and returns a Rejection when they must not land. An error
// means the check could not run; it is an infrastructure failure, never a
// verdict on the work.
type RangeCheck func(g CommitReader, base, head string) (*Rejection, error)

// CommitReader is the part of *git.Git a RangeCheck reads. AddedFiles and
// BlobBytes are builtbinary.Reader's two methods, which BinaryCheck needs to
// read the bytes a range adds (gt-rmm4u2).
type CommitReader interface {
	CommitMessages(base, head string) ([]git.CommitMessage, error)
	AddedFiles(base, head string) ([]git.AddedFile, error)
	BlobBytes(blob string) ([]byte, error)
}

// Attribution is refused only in its real forms: a Co-Authored-By or
// Signed-off-by trailer naming claude or anthropic, a "Generated with/by ...
// Claude" line, or the robot-emoji badge. A bare product mention such as
// "Claude Code hooks" in a subject is allowed: two such mentions blocked
// landings on 2026-09-30.
var (
	attributionTrailerRE   = regexp.MustCompile(`(?i)^\s*(co-authored-by|signed-off-by)\s*:.*\b(claude|anthropic)\b`)
	attributionGeneratedRE = regexp.MustCompile(`(?i)^\s*(?:🤖\s*)?generated\s+(?:with|by)\b.*\b(?:claude|anthropic)\b`)
)

// IsAttribution reports whether a commit-message line is AI attribution, the
// form the landing gate refuses and gt done strips (gt-g5fkf).
func IsAttribution(line string) bool {
	return attributionTrailerRE.MatchString(line) || attributionGeneratedRE.MatchString(line) || strings.Contains(line, "🤖")
}

// AttributionLine returns the first line of msg that is AI attribution, or
// "" when there is none.
func AttributionLine(msg string) string {
	for _, line := range strings.Split(msg, "\n") {
		if IsAttribution(line) {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// AttributionCheck refuses a range carrying AI attribution. The author can
// fix it (reword the commit), so it is rework, not human work.
func AttributionCheck(g CommitReader, base, head string) (*Rejection, error) {
	msgs, err := g.CommitMessages(base, head)
	if err != nil {
		return nil, fmt.Errorf("reading commit messages %s..%s: %w", shortSHA(base), shortSHA(head), err)
	}
	for _, m := range msgs {
		if line := AttributionLine(m.Message); line != "" {
			return &Rejection{Kind: RejectPolicy, Rework: true,
				Reason: fmt.Sprintf("commit %s carries AI attribution (%q); reword it without the attribution, rebase onto the target and re-gate", shortSHA(m.SHA), NoteField(line))}, nil
		}
	}
	return nil, nil
}

// AttributionCheckSkipping is AttributionCheck that skips the ancestors of
// upstreamRef: a commit of base..head that upstreamRef..head does not list.
// An empty upstreamRef is AttributionCheck.
func AttributionCheckSkipping(upstreamRef string) RangeCheck {
	if upstreamRef == "" {
		return AttributionCheck
	}
	return func(g CommitReader, base, head string) (*Rejection, error) {
		msgs, err := g.CommitMessages(base, head)
		if err != nil {
			return nil, fmt.Errorf("reading commit messages %s..%s: %w", shortSHA(base), shortSHA(head), err)
		}
		upstream, err := g.CommitMessages(upstreamRef, head)
		if err != nil {
			return nil, fmt.Errorf("reading commit messages %s..%s: %w", upstreamRef, shortSHA(head), err)
		}
		inUpstream := make(map[string]bool, len(upstream))
		for _, m := range upstream {
			inUpstream[m.SHA] = true
		}
		for _, m := range msgs {
			if line := AttributionLine(m.Message); inUpstream[m.SHA] && line != "" {
				return &Rejection{Kind: RejectPolicy, Rework: true,
					Reason: fmt.Sprintf("commit %s carries AI attribution (%q); reword it without the attribution, rebase onto the target and re-gate", shortSHA(m.SHA), NoteField(line))}, nil
			}
		}
		return nil, nil
	}
}
