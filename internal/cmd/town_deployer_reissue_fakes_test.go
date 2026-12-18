package cmd

import (
	"context"
	"crypto/rand"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

type reissueFake struct {
	fail    string
	cert    []byte
	answers map[string]string
	calls   []string
	days    []int
}

var _ deployerreissue.Switcher = (*reissueFake)(nil)

func newReissueFake(t *testing.T, id deployercred.Identity, fail string) *reissueFake {
	t.Helper()
	return &reissueFake{
		fail:    fail,
		cert:    newReissueCert(t, id, time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)),
		answers: reissueProofAnswers(id),
	}
}

func (f *reissueFake) Make(_ context.Context, id deployercred.Identity, days int, _ string) ([]byte, string, error) {
	f.calls = append(f.calls, "make")
	f.days = append(f.days, days)
	if f.fail == "make" {
		return nil, "", errors.New("reissue fake: make failed")
	}
	_, csrYAML, err := deployercred.NewRequest(id, time.Duration(days)*24*time.Hour, rand.Reader)
	if err != nil {
		return nil, "", err
	}
	return csrYAML, "new/" + string(id), nil
}

func (f *reissueFake) Kube(_ context.Context, _ []byte, args ...string) ([]byte, error) {
	f.calls = append(f.calls, "kube")
	if f.fail == "issue" {
		return nil, errors.New("reissue fake: issue failed")
	}
	if len(args) > 0 && args[0] == "get" {
		return f.cert, nil
	}
	return nil, nil
}

func (f *reissueFake) Write(_ context.Context, id deployercred.Identity, newDir string, _ []byte) (string, error) {
	f.calls = append(f.calls, "write")
	if f.fail == "write" {
		return "", errors.New("reissue fake: write failed")
	}
	return filepath.Join(newDir, deployerNamedKubeconfig(id)), nil
}

func (f *reissueFake) Probe(_ context.Context, _ string, args ...string) (string, error) {
	f.calls = append(f.calls, "probe")
	key := strings.Join(args, " ")
	if f.fail == "reissue" && strings.HasPrefix(key, "auth whoami") {
		return "wrong-identity", nil
	}
	return f.answers[key], nil
}

func (f *reissueFake) Switch(_ context.Context, _ deployercred.Identity, _ string) error {
	f.calls = append(f.calls, "switch")
	return nil
}

func TestReissueFakeRecords(t *testing.T) {
	t.Parallel()
	const id = deployercred.IdentityApply
	f := newReissueFake(t, id, "")
	ctx := t.Context()
	if _, _, err := f.Make(ctx, id, 30, "20261218T120000Z"); err != nil {
		t.Fatalf("Make: %v", err)
	}
	if _, err := f.Kube(ctx, nil, "get", "csr", string(id), "-o", "jsonpath={.status.certificate}"); err != nil {
		t.Fatalf("Kube: %v", err)
	}
	newDir := "new/" + string(id)
	kubeconfig, err := f.Write(ctx, id, newDir, []byte("cert"))
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if _, err := f.Probe(ctx, kubeconfig, "auth", "whoami", "-o", "jsonpath={.status.userInfo.username}"); err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if err := f.Switch(ctx, id, newDir); err != nil {
		t.Fatalf("Switch: %v", err)
	}
	wantCalls := []string{"make", "kube", "write", "probe", "switch"}
	if !slices.Equal(f.calls, wantCalls) {
		t.Errorf("calls: got %v, want %v", f.calls, wantCalls)
	}
	if !slices.Equal(f.days, []int{30}) {
		t.Errorf("days: got %v, want [30]", f.days)
	}
}

func TestReissueFakeFails(t *testing.T) {
	t.Parallel()
	// stepOf names the one method each fail value makes return an error. The
	// reissue value fails by its whoami answer instead, so no method errors.
	stepOf := map[string]string{"make": "make", "issue": "kube", "write": "write"}
	for _, fail := range []string{"", "make", "issue", "write", "reissue"} {
		for _, id := range []deployercred.Identity{deployercred.IdentityApply, deployercred.IdentityOps, deployercred.IdentityBirdRead} {
			t.Run(string(id)+" fail="+fail, func(t *testing.T) {
				t.Parallel()
				f := newReissueFake(t, id, fail)
				ctx := t.Context()
				newDir := "new/" + string(id)
				_, _, makeErr := f.Make(ctx, id, 30, "20261218T120000Z")
				_, kubeErr := f.Kube(ctx, nil, "get", "csr", string(id), "-o", "jsonpath={.status.certificate}")
				kubeconfig, writeErr := f.Write(ctx, id, newDir, []byte("cert"))
				whoami, probeErr := f.Probe(ctx, kubeconfig, "auth", "whoami", "-o", "jsonpath={.status.userInfo.username}")
				switchErr := f.Switch(ctx, id, newDir)
				failed := map[string]bool{"make": makeErr != nil, "kube": kubeErr != nil, "write": writeErr != nil, "probe": probeErr != nil, "switch": switchErr != nil}
				for step, got := range failed {
					if want := step == stepOf[fail]; got != want {
						t.Errorf("%s errored=%v, want %v", step, got, want)
					}
				}
				wantCalls := []string{"make", "kube", "write", "probe", "switch"}
				if !slices.Equal(f.calls, wantCalls) {
					t.Errorf("calls: got %v, want %v", f.calls, wantCalls)
				}
				if (whoami == string(id)) != (fail != "reissue") {
					t.Errorf("whoami: got %q for %s, fail=%q", whoami, id, fail)
				}
				if err := deployerreissue.Prove(ctx, f.Probe, id, kubeconfig); (err == nil) != (fail != "reissue") {
					t.Errorf("Prove: got err=%v, fail=%q", err, fail)
				}
			})
		}
	}
}
