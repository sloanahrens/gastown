package daemon

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestImagePinsOldestLog: the call is git log over pin..tip in the repository
// given, and the smallest committer time it prints is the answer.
func TestImagePinsOldestLog(t *testing.T) {
	t.Parallel()
	pin, tip := strings.Repeat("a", 40), strings.Repeat("b", 40)
	var argv []string
	d := &Daemon{execCmd: func(cmd *exec.Cmd) ([]byte, []byte, error) {
		argv = cmd.Args
		return []byte("1700000009\n1700000002\n1700000005\n"), nil, nil
	}}
	got, err := d.imagePinsOldestLog(context.Background(), "/pins/repo.git", pin, tip)
	require.NoError(t, err)
	require.Equal(t, int64(1700000002), got.Unix(), "the oldest committer time in the log is answered")
	require.Equal(t, []string{"git", "--git-dir=/pins/repo.git", "log", "--format=%ct", pin + ".." + tip}, argv, "the call is log over pin..tip in the repository given")
}

// TestImagePinsOldestLogRefusals: a failed git call and an output with no
// readable committer time are each an error that answers no time.
func TestImagePinsOldestLogRefusals(t *testing.T) {
	t.Parallel()
	pin, tip := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, tt := range []struct {
		name, out string
		gitErr    error
		wantErr   string
	}{
		{name: "a failed git call", gitErr: errors.New("git log: exit status 128"), wantErr: "git log"},
		{name: "an output with no committer time", out: "\n\n", wantErr: "no committer time"},
		{name: "an output that is not a time", out: "1700000005\nnot-a-time\n", wantErr: "not a unix time"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{execCmd: func(*exec.Cmd) ([]byte, []byte, error) {
				return []byte(tt.out), nil, tt.gitErr
			}}
			got, err := d.imagePinsOldestLog(context.Background(), "/pins/repo.git", pin, tip)
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
			if tt.gitErr != nil {
				require.ErrorIs(t, err, tt.gitErr, "the git call's error is returned, not replaced")
			}
			require.True(t, got.IsZero(), "a refused read answers no time, not a guessed one")
		})
	}
}
