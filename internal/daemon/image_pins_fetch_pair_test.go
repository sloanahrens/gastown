package daemon

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// TestImagePinsFetchPair: two full shas create the patrol's scratch repository,
// run the filtered fetch into its pin-tip ref, and answer that repository for
// the caller's own git read (gt-4xoijm).
func TestImagePinsFetchPair(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	repo := imagePinsScratchRepo(town)
	url, pin, tip := pinsReadPinURL("devops"), pinsReadDevopsCommit, pinsReadDevopsTip
	var argv [][]string
	d := imagePinsTestDaemonFor(&Config{TownRoot: town}, io.Discard)
	d.execCmd = func(cmd *exec.Cmd) ([]byte, []byte, error) {
		argv = append(argv, cmd.Args)
		return nil, nil, nil
	}

	got, err := d.imagePinsFetchPair(context.Background(), url, pin, tip)
	if err != nil || got != repo {
		t.Fatalf("imagePinsFetchPair = %q, %v; want the scratch repository %q", got, err, repo)
	}
	if len(argv) != 2 {
		t.Fatalf("git ran %d time(s), want the scratch init and the filtered fetch: %v", len(argv), argv)
	}
	if want := []string{"git", "init", "--bare", "--quiet", repo}; !slices.Equal(argv[0], want) {
		t.Errorf("the first git call = %v, want the scratch repository's creation %v", argv[0], want)
	}
	wantFetch := []string{"git", "--git-dir=" + repo, "fetch", "--filter=blob:none", url, "+main:refs/gt/pin-tip"}
	if !slices.Equal(argv[1], wantFetch) {
		t.Errorf("the second git call = %v, want the filtered fetch %v", argv[1], wantFetch)
	}
}

// TestImagePinsFetchPairRefusals: a short pin and a short tip are refused before
// any git call, and a failed scratch create and a failed fetch are errors, never
// a repository the caller can read in (gt-4xoijm).
func TestImagePinsFetchPairRefusals(t *testing.T) {
	t.Parallel()
	boom := errors.New("git exited 128")
	for _, tt := range []struct {
		name, pin, tip, fails, want string
	}{
		{name: "a short pin", pin: "444444", tip: pinsReadDevopsTip, want: `pin "444444"`},
		{name: "a short tip", pin: pinsReadDevopsCommit, tip: "dddddd", want: `tip "dddddd"`},
		{name: "the scratch create fails", pin: pinsReadDevopsCommit, tip: pinsReadDevopsTip, fails: "init", want: "creating the image pins scratch repository"},
		{name: "the fetch fails", pin: pinsReadDevopsCommit, tip: pinsReadDevopsTip, fails: "fetch", want: "git fetch"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			d := imagePinsTestDaemonFor(&Config{TownRoot: t.TempDir()}, io.Discard)
			d.execCmd = func(cmd *exec.Cmd) ([]byte, []byte, error) {
				calls++
				if tt.fails != "" && slices.Contains(cmd.Args, tt.fails) {
					return nil, []byte("fatal: bad revision\nhint: more\n"), boom
				}
				return nil, nil, nil
			}

			repo, err := d.imagePinsFetchPair(context.Background(), pinsReadPinURL("devops"), tt.pin, tt.tip)
			if err == nil || repo != "" || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("imagePinsFetchPair = %q, %v; want an error saying %q, no repository", repo, err, tt.want)
			}
			if tt.fails == "" && calls != 0 {
				t.Errorf("git ran %d time(s) for a sha that is not full hex, want none", calls)
			}
			if tt.fails == "fetch" && calls != 2 {
				t.Errorf("git ran %d time(s) after the failed fetch, want the scratch init and the failed fetch alone", calls)
			}
		})
	}
}
