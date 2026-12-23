package session

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/steveyegge/gastown/internal/sandbox"
)

const resultPresentScript = `if test -f "` + sandboxOutboxDir + `/` + sandboxOutboxResult + `"; then echo present; else echo absent; fi`

// SandboxOutboxResultPresent reports whether name's outbox holds result.json
// (gt-h7ft58); a failed exec or other answer is an error, never absent.
func SandboxOutboxResultPresent(gateway, name string) (bool, error) {
	return sandboxOutboxResultPresentWith(&sandbox.CLI{Gateway: gateway}, name)
}

// sandboxOutboxResultPresentWith answers over a caller-built CLI, for tests.
func sandboxOutboxResultPresentWith(cli *sandbox.CLI, name string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), sandboxPhaseTimeout)
	defer cancel()
	out, _, err := cli.Exec(ctx, name, nil, []string{"sh", "-c", resultPresentScript}, nil)
	if err != nil {
		// Exec's error carries stderr, so report the failure without wrapping it.
		return false, fmt.Errorf("asking sandbox %s for its outbox result: exec failed", name)
	}
	switch strings.TrimSpace(string(out)) {
	case "present":
		return true, nil
	case "absent":
		return false, nil
	}
	return false, fmt.Errorf("sandbox %s gave an unrecognized answer to the outbox result question", name)
}

// sandboxOutboxAsideDir is the sibling of the outbox that holds leftover files
// moved aside (gt-mvqu9u); inside the outbox the listing would refuse them.
const sandboxOutboxAsideDir = sandboxHome + "/.gt/outbox-aside"

// sandboxAsideTag is the one shape a tag may take: it lands in a file name in the script.
var sandboxAsideTag = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// sandboxAsideExistsMarker is the one line the move-aside script writes to stderr
// when an aside file is already in the way (gt-9i08nw); it is the only stderr named in an error.
const sandboxAsideExistsMarker = "aside file exists"

// SandboxOutboxMoveAside moves name's leftover outbox files aside under tag, never deleting them.
func SandboxOutboxMoveAside(gateway, name, tag string) error {
	return sandboxOutboxMoveAsideWith(&sandbox.CLI{Gateway: gateway}, name, tag)
}

// sandboxOutboxMoveAsideWith moves over a caller-built CLI, for tests; a tag
// that is not a plain name is refused before any exec.
func sandboxOutboxMoveAsideWith(cli *sandbox.CLI, name, tag string) error {
	if strings.HasPrefix(tag, ".") || !sandboxAsideTag.MatchString(tag) {
		return fmt.Errorf("outbox-aside tag %q must match ^[A-Za-z0-9._-]{1,64}$ and not start with a dot", tag)
	}
	var script strings.Builder
	script.WriteString(`mkdir -p "` + sandboxOutboxAsideDir + `" || exit 1; `)
	// mv replaces an existing destination silently, so every destination is checked before the first mv (gt-9i08nw).
	for _, f := range sandboxOutboxFiles {
		from, to := sandboxOutboxDir+"/"+f, sandboxOutboxAsideDir+"/"+f+"."+tag
		script.WriteString(`if test -f "` + from + `" && test -e "` + to + `"; then echo "` + sandboxAsideExistsMarker + `" >&2; exit 1; fi; `)
	}
	for _, f := range sandboxOutboxFiles {
		from, to := sandboxOutboxDir+"/"+f, sandboxOutboxAsideDir+"/"+f+"."+tag
		script.WriteString(`if test -f "` + from + `"; then mv "` + from + `" "` + to + `" || exit 1; fi; `)
	}
	ctx, cancel := context.WithTimeout(context.Background(), sandboxPhaseTimeout)
	defer cancel()
	if _, stderr, err := cli.Exec(ctx, name, nil, []string{"sh", "-c", script.String()}, nil); err != nil {
		// Only the script's own marker is named; any other stderr is dropped, since it can carry secrets.
		if strings.TrimSpace(string(stderr)) == sandboxAsideExistsMarker {
			return fmt.Errorf("moving sandbox %s outbox files aside: an aside file for this tag already exists", name)
		}
		return fmt.Errorf("moving sandbox %s outbox files aside: exec failed", name)
	}
	return nil
}
