package session

import (
	"context"
	"fmt"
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
