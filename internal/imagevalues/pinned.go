package imagevalues

import (
	"fmt"
	"strings"
)

// Pinned returns the reference a sandbox creates for the polecat image: ref at
// the digest values recorded for running, never the tag ref carries, because
// the sandbox registry takes writes with no login. A digest ref, or a ref
// whose last path segment without its tag is not PolecatImage, is returned
// unchanged. It reads no file.
func Pinned(values Values, found bool, ref, running string) (string, error) {
	if strings.Contains(ref, "@sha256:") {
		return ref, nil
	}
	slash := strings.LastIndex(ref, "/") + 1
	name, _, _ := strings.Cut(ref[slash:], ":")
	if name != PolecatImage {
		return ref, nil
	}
	at := strings.LastIndex(values.Polecat, "@")
	if !found || len(running) < 7 || !strings.HasPrefix(values.Commit, running) || at < 0 || !ValidDigest(values.Polecat[at+1:]) {
		recorded := "none recorded"
		if found {
			recorded = fmt.Sprintf("commit %q", values.Commit)
		}
		return "", fmt.Errorf("imagevalues: cannot pin %q for running commit %q: recorded %s", ref, running, recorded)
	}
	return ref[:slash] + name + "@" + values.Polecat[at+1:], nil
}
