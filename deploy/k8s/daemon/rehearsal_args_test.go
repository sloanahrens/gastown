package daemon

import "slices"
import "testing"

// TestRehearsalArgsCarryTheFlag holds RehearsalFlag last on a rehearsal's args and absent from a live render's.
func TestRehearsalArgsCarryTheFlag(t *testing.T) {
	t.Parallel()
	t.Run("rehearsal", func(t *testing.T) {
		t.Parallel()
		args := mustBuild(t, rehearsalValues(t)).Deployment.Spec.Template.Spec.Containers[0].Args
		if len(args) == 0 || args[len(args)-1] != RehearsalFlag {
			t.Errorf("the rehearsal's args = %q, want %q last", args, RehearsalFlag)
		}
	})
	t.Run("live golden values", func(t *testing.T) {
		t.Parallel()
		if args := mustBuild(t, goldenValues(t)).Deployment.Spec.Template.Spec.Containers[0].Args; slices.Contains(args, RehearsalFlag) {
			t.Errorf("the live render's args = %q, want no %q", args, RehearsalFlag)
		}
	})
}

// TestRehearsalArgsKeepTheForgePair holds the args before RehearsalFlag: the forge pair when a host is given, the flag alone otherwise.
func TestRehearsalArgsKeepTheForgePair(t *testing.T) {
	t.Parallel()
	t.Run("a forge host", func(t *testing.T) {
		t.Parallel()
		v := rehearsalValues(t)
		v.ForgeHost = "forgejo:3000"
		want := []string{"--forge-host", "forgejo:3000", "--forge-token-file", "/run/secrets/forge-token", RehearsalFlag}
		if args := mustBuild(t, v).Deployment.Spec.Template.Spec.Containers[0].Args; !slices.Equal(args, want) {
			t.Errorf("the rehearsal's args = %q, want %q", args, want)
		}
	})
	t.Run("no forge host", func(t *testing.T) {
		t.Parallel()
		v := rehearsalValues(t)
		v.ForgeHost = ""
		if args, want := mustBuild(t, v).Deployment.Spec.Template.Spec.Containers[0].Args, []string{RehearsalFlag}; !slices.Equal(args, want) {
			t.Errorf("the rehearsal's args = %q, want %q", args, want)
		}
	})
}
