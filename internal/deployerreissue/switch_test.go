package deployerreissue

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/deployercred"
)

const (
	checkWhoami   = "auth whoami -o jsonpath={.status.userInfo.username}"
	checkSecrets  = "auth can-i get secrets -n gt"
	checkExec     = "auth can-i create pods --subresource=exec -n gt"
	checkPatch    = "auth can-i patch deployments -n gt"
	checkEscalate = "auth can-i escalate clusterrole/deployer-policy"
	newKubeconfig = "new.kubeconfig"
	newDir        = "new"
)

// fakeProbe answers from answers and fails on errKey. It refuses any other
// kubeconfig and any unanswered command, so a probe outside the four checks fails.
type fakeProbe struct {
	answers map[string]string
	errKey  string
	err     error
	calls   int
	argv    [][]string
}

func (f *fakeProbe) probe(_ context.Context, kubeconfig string, args ...string) (string, error) {
	f.calls++
	f.argv = append(f.argv, args)
	key := strings.Join(args, " ")
	if kubeconfig != newKubeconfig {
		return "", errors.New("not the new kubeconfig")
	}
	if key == f.errKey {
		return "", f.err
	}
	answer, ok := f.answers[key]
	if !ok {
		return "", errors.New("no fake answer for " + key)
	}
	return answer, nil
}

// fakeSwitcher records each switch as "identity dir".
type fakeSwitcher struct {
	err   error
	calls []string
}

func (f *fakeSwitcher) Switch(_ context.Context, id deployercred.Identity, dir string) error {
	f.calls = append(f.calls, string(id)+" "+dir)
	return f.err
}

// good returns the replies id gets when every check answers as id should.
func good(id deployercred.Identity) map[string]string {
	exec, patch, escalate := "no", "no", "no"
	switch id {
	case deployercred.IdentityApply:
		patch = "yes"
	case deployercred.IdentityOps:
		exec = "yes"
	case deployercred.IdentityPolicy:
		escalate = "yes"
	}
	return map[string]string{checkWhoami: string(id), checkSecrets: "no", checkExec: exec, checkPatch: patch, checkEscalate: escalate}
}

// TestProveAcceptsPolicyAnswers: the policy identity runs five checks, and the
// fifth, the escalate check, must answer yes.
func TestProveAcceptsPolicyAnswers(t *testing.T) {
	t.Parallel()
	probe := &fakeProbe{answers: good(deployercred.IdentityPolicy)}
	if err := Prove(t.Context(), probe.probe, deployercred.IdentityPolicy, newKubeconfig); err != nil {
		t.Fatalf("Prove(policy) = %v; want nil", err)
	}
	if probe.calls != 5 {
		t.Errorf("Prove(policy) ran %d probes; want 5", probe.calls)
	}
}

func TestProveAcceptsEachIdentitysAnswers(t *testing.T) {
	t.Parallel()
	for _, id := range []deployercred.Identity{deployercred.IdentityApply, deployercred.IdentityOps, deployercred.IdentityBirdRead} {
		t.Run(string(id), func(t *testing.T) {
			t.Parallel()
			probe := &fakeProbe{answers: good(id)}
			if err := Prove(t.Context(), probe.probe, id, newKubeconfig); err != nil {
				t.Fatalf("Prove(%s) = %v; want nil", id, err)
			}
			if probe.calls != 4 {
				t.Errorf("Prove(%s) ran %d probes; want 4", id, probe.calls)
			}
			sw := &fakeSwitcher{}
			if err := Reissue(t.Context(), probe.probe, sw, id, newDir, newKubeconfig); err != nil {
				t.Fatalf("Reissue(%s) = %v; want nil", id, err)
			}
			if want := []string{string(id) + " " + newDir}; !slices.Equal(sw.calls, want) {
				t.Errorf("Reissue(%s) switched %v; want %v", id, sw.calls, want)
			}
		})
	}
}

// TestReissueNeverSwitchesAfterFailedProof: each wrong answer names its check
// and leaves the switcher untouched, so a Reissue that switches anyway fails here.
func TestReissueNeverSwitchesAfterFailedProof(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key, answer, check string
		id                       deployercred.Identity
	}{
		{"wrong whoami name", checkWhoami, "gt-deployer-ops", checkWhoami, deployercred.IdentityApply},
		{"whoami table text", checkWhoami, "ATTRIBUTE   VALUE\nUsername   gt-deployer-ops", checkWhoami, deployercred.IdentityOps},
		{"yes on secrets", checkSecrets, "yes", checkSecrets, deployercred.IdentityApply},
		{"missing exec for ops", checkExec, "no", checkExec, deployercred.IdentityOps},
		{"exec for apply", checkExec, "yes", checkExec, deployercred.IdentityApply},
		{"patch for ops", checkPatch, "yes", checkPatch, deployercred.IdentityOps},
		{"patch missing for apply", checkPatch, "no", checkPatch, deployercred.IdentityApply},
		{"unexpected answer", checkExec, "maybe", checkExec, deployercred.IdentityOps},
		{"escalate no for policy", checkEscalate, "no", checkEscalate, deployercred.IdentityPolicy},
		{"patch yes for policy", checkPatch, "yes", checkPatch, deployercred.IdentityPolicy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			probe := &fakeProbe{answers: good(tc.id)}
			probe.answers[tc.key] = tc.answer
			sw := &fakeSwitcher{}
			err := Reissue(t.Context(), probe.probe, sw, tc.id, newDir, newKubeconfig)
			if err == nil || !strings.Contains(err.Error(), tc.check) {
				t.Fatalf("Reissue(%s) = %v; want an error naming %q", tc.id, err, tc.check)
			}
			if len(sw.calls) != 0 {
				t.Errorf("Reissue switched %v after a failed proof; want none", sw.calls)
			}
		})
	}
}

// TestProveAsksWhoamiForBareUserName: the whoami probe must receive exactly this
// argument list, so a probe that asks for the table instead of the bare name fails.
func TestProveAsksWhoamiForBareUserName(t *testing.T) {
	t.Parallel()
	probe := &fakeProbe{answers: good(deployercred.IdentityApply)}
	if err := Prove(t.Context(), probe.probe, deployercred.IdentityApply, newKubeconfig); err != nil {
		t.Fatalf("Prove = %v; want nil", err)
	}
	want := []string{"auth", "whoami", "-o", "jsonpath={.status.userInfo.username}"}
	if len(probe.argv) == 0 || !slices.Equal(probe.argv[0], want) {
		t.Errorf("whoami probe got %q; want %q", probe.argv, want)
	}
}

func TestReissueSwitchesNothingOnProbeError(t *testing.T) {
	t.Parallel()
	errProbe := errors.New("cluster unreachable")
	probe := &fakeProbe{answers: good(deployercred.IdentityApply), errKey: checkPatch, err: errProbe}
	sw := &fakeSwitcher{}
	err := Reissue(t.Context(), probe.probe, sw, deployercred.IdentityApply, newDir, newKubeconfig)
	if !errors.Is(err, errProbe) || !strings.Contains(err.Error(), checkPatch) {
		t.Fatalf("Reissue = %v; want the probe error naming %q", err, checkPatch)
	}
	if len(sw.calls) != 0 {
		t.Errorf("Reissue switched %v after a probe error; want none", sw.calls)
	}
}

func TestReissueWrapsSwitchError(t *testing.T) {
	t.Parallel()
	errSwitch := errors.New("rename failed")
	probe := &fakeProbe{answers: good(deployercred.IdentityOps)}
	sw := &fakeSwitcher{err: errSwitch}
	err := Reissue(t.Context(), probe.probe, sw, deployercred.IdentityOps, newDir, newKubeconfig)
	if !errors.Is(err, errSwitch) {
		t.Fatalf("Reissue = %v; want the switch error wrapped", err)
	}
	if len(sw.calls) != 1 {
		t.Errorf("Reissue switched %d times; want 1", len(sw.calls))
	}
}

func TestProveRefusesNonReissueIdentity(t *testing.T) {
	t.Parallel()
	probe := &fakeProbe{answers: map[string]string{}}
	if err := Prove(t.Context(), probe.probe, deployercred.IdentityHook, newKubeconfig); err == nil {
		t.Fatal("Prove(hook) = nil; want a refusal")
	}
	if probe.calls != 0 {
		t.Errorf("Prove(hook) ran %d probes; want none", probe.calls)
	}
}
