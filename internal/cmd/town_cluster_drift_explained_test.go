package cmd

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/deploy/k8s"
	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// driftAbsentAllEntries is the three mac-watch (absent) entries as a file of
// its own, built with the helpers the other cases use, expiring 2027-01-04.
func driftAbsentAllEntries() []byte {
	const expires = "2027-01-04"
	return []byte(driftExceptionsYAML(
		driftExceptionEntryYAML("ServiceAccount/gt/mac-watch", driftAbsentPath, "explained for the test", "overseer", expires),
		driftExceptionEntryYAML("Role/gt/mac-watch", driftAbsentPath, "explained for the test", "overseer", expires),
		driftExceptionEntryYAML("RoleBinding/gt/mac-watch", driftAbsentPath, "explained for the test", "overseer", expires),
	))
}

func driftExceptionsFor(object, path, expires string) func() []byte {
	return func() []byte {
		return []byte(driftExceptionsYAML(driftExceptionEntryYAML(object, path, "explained for the test", "overseer", expires)))
	}
}

// TestTownClusterDriftExplained holds the exceptions file through the compare.
func TestTownClusterDriftExplained(t *testing.T) {
	t.Parallel()
	const tz = "spec.template.spec.containers[name=daemon].env[name=TZ].value"
	d, out, town := driftTestSeams(t, nil)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	daemon := "Deployment/" + m.Deployment.Metadata.Namespace + "/" + k8sdaemon.Name

	t.Run("an explained difference exits 0 and the fake runner reads only with get", func(t *testing.T) {
		d.kubectl = driftAnswering(t, m, func(t *testing.T, live map[string]any) {
			if live["kind"] == "Deployment" {
				driftEnvOf(t, driftContainer(t, live, k8sdaemon.Name), "TZ")["value"] = "UTC"
			}
		})
		d.exceptions = driftExceptionsFor(daemon, tz, "2026-12-01")
		if got := driftExit(runClusterDrift(context.Background(), d)); got != 0 {
			t.Fatalf("exit = %d, want 0; printed:\n%s", got, out.String())
		}
		want := "deployment/" + k8sdaemon.Name + ": explained: " + driftWantDifference(t, tz, "America/Chicago", "UTC")
		if !strings.Contains(out.String(), want) {
			t.Errorf("printed\n%s, want %q", out, want)
		}
	})
	t.Run("an absent object stays drift", func(t *testing.T) {
		out.Reset()
		answer := driftAnswering(t, m, nil)
		d.kubectl = func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
			if len(args) > 1 && args[1] == "priorityclass/gt-control-plane" {
				return "", 0, nil
			}
			return answer(ctx, dir, env, name, args...)
		}
		d.exceptions = driftExceptionsFor("PriorityClass//gt-control-plane", "kind", "2026-12-01")
		if got := driftExit(runClusterDrift(context.Background(), d)); got != 1 {
			t.Fatalf("exit = %d, want 1; printed:\n%s", got, out.String())
		}
		if slices.ContainsFunc(driftLines(out), func(l string) bool { return strings.Contains(l, ": explained:") }) {
			t.Errorf("printed an explained line for an absent object:\n%s", out)
		}
	})
	t.Run("an expired entry exits 2 naming it", func(t *testing.T) {
		out.Reset()
		d.kubectl = driftNoRead(t)
		d.exceptions = driftExceptionsFor(daemon, "spec.replicas", "2026-11-18")
		err := runClusterDrift(context.Background(), d)
		if got := driftExit(err); got != driftExitUnreadable {
			t.Fatalf("exit = %d, want %d (err: %v)", got, driftExitUnreadable, err)
		}
		if want := daemon + " path spec.replicas expired after 2026-11-18"; !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	})

	t.Run("the same path on another object stays unexplained", func(t *testing.T) {
		d, out, town := driftTestSeams(t, func(f *clusterRenderFlags) { f.dashboard = true })
		m := driftTestRendered(t, d, driftTestFlags(t, town))
		d.kubectl = driftAnswering(t, m, func(t *testing.T, live map[string]any) {
			if live["kind"] == "Deployment" {
				driftObjectAt(live, "spec")["replicas"] = float64(7)
			}
		})
		d.exceptions = driftExceptionsFor(daemon, "spec.replicas", "2026-12-01")
		if got := driftExit(runClusterDrift(context.Background(), d)); got != 1 {
			t.Fatalf("exit = %d, want 1; printed:\n%s", got, out.String())
		}
		diff := driftWantDifference(t, "spec.replicas", 1, float64(7))
		if !strings.Contains(out.String(), "deployment/"+k8sdaemon.Name+": explained: "+diff) ||
			!strings.Contains(out.String(), "deployment/"+k8sdaemon.DashboardName+": "+diff) {
			t.Errorf("printed\n%s, want the path explained only for %s", out, k8sdaemon.Name)
		}
	})
}

// driftAbsentRun runs the compare with the named resources absent from the
// cluster, the exceptions and clock the case names, and returns its exit, its
// error and the lines it printed.
func driftAbsentRun(t *testing.T, absent []string, exceptions func() []byte, mutate func(*testing.T, map[string]any), now time.Time) (int, error, []string) {
	d, out, town := driftTestSeams(t, nil)
	answer := driftAnswering(t, driftTestRendered(t, d, driftTestFlags(t, town)), mutate)
	d.kubectl = func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		if len(args) > 1 && slices.Contains(absent, args[1]) {
			return "", 0, nil
		}
		return answer(ctx, dir, env, name, args...)
	}
	if exceptions != nil {
		d.exceptions = exceptions
	}
	d.now = func() time.Time { return now }
	err := runClusterDrift(context.Background(), d)
	return driftExit(err), err, driftLines(out)
}

// TestTownClusterDriftExplainsAnAbsentStaticObject holds the (absent) path to one
// object's whole absence, and every other absent object to drift.
func TestTownClusterDriftExplainsAnAbsentStaticObject(t *testing.T) {
	t.Parallel()
	all := []string{"serviceaccount/mac-watch", "role/mac-watch", "rolebinding/mac-watch"}
	role := []string{"role/mac-watch"}
	cases := []struct {
		name        string
		absent      []string
		exceptions  func() []byte
		mutate      func(*testing.T, map[string]any)
		want        int
		explained   []string
		unexplained []string
	}{
		{name: "the three entries", absent: all, exceptions: driftAbsentAllEntries, explained: all},
		{name: "the shipped file", absent: all, want: 1, exceptions: func() []byte { return k8s.DriftExceptionsYAML }, unexplained: all},
		{name: "no entry", absent: all, want: 1, exceptions: func() []byte { return []byte("exceptions: []\n") }, unexplained: all},
		{name: "the Role's entry only", absent: all, want: 1, exceptions: driftExceptionsFor("Role/gt/mac-watch", driftAbsentPath, "2026-12-01"), explained: role, unexplained: []string{"serviceaccount/mac-watch", "rolebinding/mac-watch"}},
		{name: "a field-path entry", absent: role, want: 1, exceptions: driftExceptionsFor("Role/gt/mac-watch", "rules[0].verbs", "2026-12-01"), unexplained: role},
		{name: "the object present and differing", want: 1, unexplained: role, mutate: func(t *testing.T, live map[string]any) {
			if metadata, ok := live["metadata"].(map[string]any); ok && live["kind"] == "Role" && metadata["name"] == "mac-watch" {
				live["rules"].([]any)[0].(map[string]any)["verbs"] = []any{"watch", "list"}
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _, lines := driftAbsentRun(t, tc.absent, tc.exceptions, tc.mutate, driftExceptionsNow())
			if got != tc.want {
				t.Fatalf("exit = %d, want %d; printed %q", got, tc.want, lines)
			}
			printed := strings.Join(lines, "\n")
			for _, resource := range tc.explained {
				if !strings.Contains(printed, resource+": explained: ") {
					t.Errorf("printed %q, want an explained line for %s", lines, resource)
				}
			}
			for _, resource := range tc.unexplained {
				if strings.Contains(printed, resource+": explained: ") || !strings.Contains(printed, resource+": ") {
					t.Errorf("printed %q, want an unexplained line for %s", lines, resource)
				}
			}
		})
	}
}

// TestTownClusterDriftRedAfterAnAbsentEntryExpires holds the entry's expiry to a
// review date: a run one day later refuses it, and the expiry day still holds.
func TestTownClusterDriftRedAfterAnAbsentEntryExpires(t *testing.T) {
	t.Parallel()
	all := []string{"serviceaccount/mac-watch", "role/mac-watch", "rolebinding/mac-watch"}
	t.Run("one day after the expiry", func(t *testing.T) {
		got, err, lines := driftAbsentRun(t, all, driftAbsentAllEntries, nil, time.Date(2027, 1, 5, 12, 0, 0, 0, time.UTC))
		if got != driftExitUnreadable {
			t.Fatalf("exit = %d, want %d; error %v; printed %q", got, driftExitUnreadable, err, lines)
		}
		for _, want := range []string{"mac-watch", "2027-01-04"} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("error %v, want one naming %q", err, want)
			}
		}
	})
	t.Run("on the expiry day", func(t *testing.T) {
		if got, err, lines := driftAbsentRun(t, all, driftAbsentAllEntries, nil, time.Date(2027, 1, 4, 12, 0, 0, 0, time.UTC)); got != 0 {
			t.Fatalf("exit = %d, want 0; error %v; printed %q", got, err, lines)
		}
	})
}

// TestTownClusterDriftExceptionsWiring refuses a run with no file or clock.
func TestTownClusterDriftExceptionsWiring(t *testing.T) {
	t.Parallel()
	for _, drop := range []func(*clusterDriftDeps){func(d *clusterDriftDeps) { d.exceptions = nil }, func(d *clusterDriftDeps) { d.now = nil }} {
		d, _, _ := driftTestSeams(t, nil)
		d.kubectl = driftNoRead(t)
		drop(&d)
		if err := runClusterDrift(context.Background(), d); driftExit(err) != driftExitUnreadable {
			t.Fatalf("exit = %d, want %d (err: %v)", driftExit(err), driftExitUnreadable, err)
		}
	}
}
