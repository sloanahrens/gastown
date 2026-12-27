package daemon

import (
	"os"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/version"
)

// TestSandboxImagePinCheck: a missing file, a bad reference and a path that
// cannot be read (a directory) each file one escalation holding the running
// commit and the way out; a good reference files none.
func TestSandboxImagePinCheck(t *testing.T) {
	t.Parallel()
	const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, row := range []struct {
		content, wantMsg string
		dir              bool
	}{
		{"", "is missing", false},
		{"gastown-polecat:dev", "gastown-polecat:dev", false},
		{"registry.test:5001/gastown-polecat@" + digest, "", false},
		{"", "cannot be read", true},
	} {
		reg := newDevTagRegistry()
		reg.addImage("dev", devTagRunningCommit)
		d, n, _ := devTagDaemon(t, reg)
		d.podMode = true
		path := t.TempDir() + "/polecat-image"
		if row.dir {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		} else if row.content != "" {
			if err := os.WriteFile(path, []byte(row.content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		d.polecatDevTagSeams.imagePinFile = path
		pinned, perr := d.polecatImagePin(path)
		d.publishPolecatDevTag()
		got := n.got()
		if row.wantMsg == "" {
			if len(got) != 0 || perr != nil || pinned != "gastown-polecat@"+digest {
				t.Fatalf("content %q: escalations = %+v, pinned = %q (err %v), want none and the pinned digest", row.content, got, pinned, perr)
			}
			continue
		}
		if perr == nil || len(got) != 1 || !strings.HasPrefix(got[0].Fingerprint, polecatImagePinSource+":") {
			t.Fatalf("content %q: escalations = %+v (err %v), want one %s escalation and an error from polecatImagePin", row.content, got, perr, polecatImagePinSource)
		}
		for _, want := range []string{"gt commit " + version.BuildCommit(), "sandbox seats will be refused", "roll the daemon (gt update)", row.wantMsg} {
			if !strings.Contains(got[0].Reason, want) {
				t.Fatalf("content %q: escalation reason %q does not hold %q", row.content, got[0].Reason, want)
			}
		}
	}
}
