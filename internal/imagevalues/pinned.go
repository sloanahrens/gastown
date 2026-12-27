package imagevalues

import (
	"fmt"
	"strings"
)

// PodPolecatImageFile is where the daemon pod projects its polecat image annotation.
const PodPolecatImageFile = "/run/gt/image/polecat-image"

// Pinned returns ref with its tag replaced by the digest of the polecat image
// reference recorded, keeping ref's registry host and port. A ref that already
// holds "@sha256:", or whose last path segment without its tag is not
// PolecatImage, is returned unchanged. It reads no file.
func Pinned(recorded, ref string) (string, error) {
	if strings.Contains(ref, "@sha256:") {
		return ref, nil
	}
	slash := strings.LastIndex(ref, "/") + 1
	name, _, _ := strings.Cut(ref[slash:], ":")
	if name != PolecatImage {
		return ref, nil
	}
	rec := strings.TrimSpace(recorded)
	if rec == "" {
		return "", fmt.Errorf("imagevalues: cannot pin %q: the recorded reference is empty", ref)
	}
	at := strings.LastIndex(rec, "@")
	if at < 0 || !ValidDigest(rec[at+1:]) || lastSegment(rec[:at]) != PolecatImage {
		return "", fmt.Errorf("imagevalues: cannot pin %q: the recorded reference %q is not a digest reference of the polecat image", ref, rec)
	}
	return ref[:slash] + name + "@" + rec[at+1:], nil
}

// lastSegment is s after its last '/'.
func lastSegment(s string) string {
	return s[strings.LastIndex(s, "/")+1:]
}
