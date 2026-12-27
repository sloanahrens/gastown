package daemon

import (
	"os"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/version"
)

// TestSandboxImagePinCheck: a missing file and a bad reference each file one
// escalation holding the running commit and the way out; a good reference files none.
func TestSandboxImagePinCheck(t *testing.T) {
	t.Parallel()
	const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, row := range []struct{ content, wantMsg string }{
		{"", "is missing"},
		{"gastown-polecat:dev", "gastown-polecat:dev"},
		{"registry.test:5001/gastown-polecat@" + digest, ""},
	} {
		reg := newDevTagRegistry()
		reg.addImage("dev", devTagRunningCommit)
		d, n, _ := devTagDaemon(t, reg)
		d.podMode = true
		path := t.TempDir() + "/polecat-image"
		if row.content != "" {
			if err := os.WriteFile(path, []byte(row.content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		d.polecatDevTagSeams.imagePinFile = path
		pinned, perr := d.polecatImagePin(path)
		d.publishPolecatDevTag()
		got := n.got()
		if row.wantMsg == "" && (len(got) != 0 || perr != nil || pinned != "gastown-polecat@"+digest) || row.wantMsg != "" && (len(got) != 1 || !strings.HasPrefix(got[0].Fingerprint, polecatImagePinSource+":") || !strings.Contains(got[0].Reason, "gt commit "+version.BuildCommit()) || !strings.Contains(got[0].Reason, "sandbox seats will be refused") || !strings.Contains(got[0].Reason, "roll the daemon (gt update)") || !strings.Contains(got[0].Reason, row.wantMsg)) {
			t.Fatalf("content %q: escalations = %+v, pinned = %q (err %v), want %q", row.content, got, pinned, perr, row.wantMsg)
		}
	}
}
