package daemon

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"slices"
	"testing"
)

// TestImagePinsBehindSince: git log over pin..tip in the scratch repository
// answers the oldest time; a failed fetch or log is an error, never a zero time.
func TestImagePinsBehindSince(t *testing.T) {
	t.Parallel()
	boom := errors.New("git exited 128")
	for _, fails := range []string{"", "fetch", "log"} {
		t.Run("fails="+fails, func(t *testing.T) {
			t.Parallel()
			var argv [][]string
			d := imagePinsTestDaemonFor(&Config{TownRoot: t.TempDir()}, io.Discard)
			d.execCmd = func(cmd *exec.Cmd) ([]byte, []byte, error) {
				argv = append(argv, cmd.Args)
				if fails != "" && slices.Contains(cmd.Args, fails) {
					return nil, nil, boom
				}
				return []byte("1700000009\n1700000002\n"), nil, nil
			}
			got, err := d.imagePinsBehindSince(context.Background())(pinsReadPinURL("devops"), pinsReadDevopsCommit, pinsReadDevopsTip)
			if fails != "" {
				if !errors.Is(err, boom) || !got.IsZero() || (fails == "fetch" && len(argv) != 2) {
					t.Fatalf("a failed %s = %v, %v after %d git calls; want its error, no time and no log", fails, got, err, len(argv))
				}
				return
			}
			want := []string{"git", "--git-dir=" + imagePinsScratchRepo(d.config.TownRoot), "log", "--format=%ct", pinsReadDevopsCommit + ".." + pinsReadDevopsTip}
			if err != nil || got.Unix() != 1700000002 || len(argv) != 3 || !slices.Equal(argv[2], want) {
				t.Fatalf("the read = %v, %v over %v; want the oldest committer time in pin..tip read by %v", got, err, argv, want)
			}
		})
	}
}
