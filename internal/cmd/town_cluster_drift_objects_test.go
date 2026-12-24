package cmd

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/deploy/k8s"
	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// TestClusterShapeDriftObjectsHoldsAClusterInStep drives the compare over every
// namespaced object a control-cluster render builds with the live objects in
// step, and over the same objects differing only in a field the API server fills
// in: neither is a difference, so each run exits 0 and prints nothing
// (gt-03u02a).
func TestClusterShapeDriftObjectsHoldsAClusterInStep(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(t *testing.T, live map[string]any)
		// read is the object the row differs in, which the run must have read:
		// an object the run never asked the cluster for could not report the
		// difference the row keeps out of the output.
		read string
	}{
		{
			name:   "every rendered object in step",
			mutate: nil,
		},
		{
			name: "a Service that differs only in its server-assigned clusterIP",
			mutate: func(_ *testing.T, live map[string]any) {
				if live["kind"] != "Service" || live["metadata"].(map[string]any)["name"] != k8sdaemon.DashboardName {
					return
				}
				driftObjectAt(live, "spec")["clusterIP"] = "10.43.0.99"
			},
			read: "service/" + k8sdaemon.DashboardName,
		},
		{
			name: "a claim that differs only in its bound volumeName and status",
			mutate: func(_ *testing.T, live map[string]any) {
				if live["kind"] != "PersistentVolumeClaim" || live["metadata"].(map[string]any)["name"] != k8sdaemon.TownStateClaim {
					return
				}
				driftObjectAt(live, "spec")["volumeName"] = "pvc-99999999-0000-4000-8000-000000000000"
				live["status"] = map[string]any{"phase": "Bound"}
			},
			read: "persistentvolumeclaim/" + k8sdaemon.TownStateClaim,
		},
		{
			name: "a hand-applied CronJob that differs only in its image",
			mutate: func(t *testing.T, live map[string]any) {
				if live["kind"] != "CronJob" || driftObjectAt(live, "metadata")["name"] != "gt-csr-approver" {
					return
				}
				driftCronJobContainer(t, live, "approve")["image"] = "other:1"
			},
			read: "cronjob/gt-csr-approver",
		},
		{
			name: "a registry prune CronJob that differs only in its image and keep-digest",
			mutate: func(t *testing.T, live map[string]any) {
				if live["kind"] != "CronJob" || driftObjectAt(live, "metadata")["name"] != registryPruneCronJob {
					return
				}
				container := driftCronJobContainer(t, live, registryPruneContainer)
				container["image"] = "other:1"
				args := container["args"].([]any)
				for i, arg := range args {
					if arg == pruneKeepDigestFlag && i+1 < len(args) {
						args[i+1] = "sha256:" + strings.Repeat("9", 64)
					}
				}
			},
			read: "cronjob/" + registryPruneCronJob,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, out, town := driftEveryObjectSeams(t)
			var reads []string
			d.kubectl = driftRecordReads(driftAnswering(t, driftTestRendered(t, d, driftTestFlags(t, town)), tc.mutate), &reads)
			err := runClusterDrift(context.Background(), d)
			if got := driftExit(err); got != 0 {
				t.Fatalf("exit = %d, want 0 (err: %v); printed:\n%s", got, err, out.String())
			}
			if got, want := driftLines(out), driftSecretLines(t); !slices.Equal(got, want) {
				t.Errorf("printed %q for a cluster in step, want only the not-compared Secret lines %q", got, want)
			}
			if tc.read != "" && !slices.Contains(reads, tc.read) {
				t.Errorf("read %q, want the row's %q among them", reads, tc.read)
			}
		})
	}
}

// TestClusterShapeDriftObjectsReportsADifference moves one field of a rendered
// namespaced object in the live one, so the run must exit 1 and name the
// resource and the path. A row whose mutation once set a literal renders it, so
// the derived value changes a render carrying it (gt-03u02a, gt-d6izyk).
func TestClusterShapeDriftObjectsReportsADifference(t *testing.T) {
	t.Parallel()
	pruneArgs, olderIdx := driftPruneIfOlderThan(t)
	cases := []struct {
		name     string
		resource string
		path     string
		rendered func(m k8sdaemon.Manifests) any
		observed func(m k8sdaemon.Manifests) any
		literal  func(m *k8sdaemon.Manifests) // sets the value the mutation once set
		mutate   func(t *testing.T, live map[string]any)
	}{
		{
			name:     "a Service port",
			resource: "service/" + k8sdaemon.DashboardName,
			path:     "spec.ports[0].port",
			rendered: func(m k8sdaemon.Manifests) any { return m.DashboardService.Spec.Ports[0].Port },
			observed: func(m k8sdaemon.Manifests) any { return m.DashboardService.Spec.Ports[0].Port + 1 },
			literal:  func(m *k8sdaemon.Manifests) { m.DashboardService.Spec.Ports[0].Port = 9000 },
			mutate: func(_ *testing.T, live map[string]any) {
				if live["kind"] != "Service" || live["metadata"].(map[string]any)["name"] != k8sdaemon.DashboardName {
					return
				}
				port := driftObjectAt(live, "spec")["ports"].([]any)[0].(map[string]any)
				port["port"] = port["port"].(float64) + 1
			},
		},
		{
			name:     "a claim's storage request",
			resource: "persistentvolumeclaim/" + k8sdaemon.TownStateClaim,
			path:     "spec.resources.requests.storage",
			rendered: func(m k8sdaemon.Manifests) any { return m.TownStateClaim.Spec.Resources.Requests["storage"] },
			observed: func(m k8sdaemon.Manifests) any { return m.TownStateClaim.Spec.Resources.Requests["storage"] + "x" },
			literal:  func(m *k8sdaemon.Manifests) { m.TownStateClaim.Spec.Resources.Requests["storage"] = "21Gi" },
			mutate: func(_ *testing.T, live map[string]any) {
				if live["kind"] != "PersistentVolumeClaim" || live["metadata"].(map[string]any)["name"] != k8sdaemon.TownStateClaim {
					return
				}
				requests := driftObjectAt(live, "spec", "resources", "requests")
				requests["storage"] = requests["storage"].(string) + "x"
			},
		},
		{
			name:     "the backup CronJob's schedule",
			resource: "cronjob/" + k8sdaemon.TrackerBackupName,
			path:     "spec.schedule",
			rendered: func(m k8sdaemon.Manifests) any { return m.TrackerBackupCronJob.Spec.Schedule },
			observed: func(k8sdaemon.Manifests) any { return "0 4 * * *" },
			mutate: func(_ *testing.T, live map[string]any) {
				if live["kind"] != "CronJob" || driftObjectAt(live, "metadata")["name"] != k8sdaemon.TrackerBackupName {
					return
				}
				driftObjectAt(live, "spec")["schedule"] = "0 4 * * *"
			},
		},
		{
			name:     "a hand-applied CronJob whose suspend differs",
			resource: "cronjob/gt-csr-approver", path: "spec.suspend",
			rendered: func(k8sdaemon.Manifests) any { return false }, observed: func(k8sdaemon.Manifests) any { return true },
			mutate: func(_ *testing.T, live map[string]any) {
				if live["kind"] != "CronJob" || driftObjectAt(live, "metadata")["name"] != "gt-csr-approver" {
					return
				}
				driftObjectAt(live, "spec")["suspend"] = true
			},
		},
		{
			name:     "a hand-applied CronJob whose schedule differs",
			resource: "cronjob/gt-csr-approver", path: "spec.schedule",
			rendered: func(k8sdaemon.Manifests) any { return "*/5 * * * *" }, observed: func(k8sdaemon.Manifests) any { return "0 0 * * *" },
			mutate: func(_ *testing.T, live map[string]any) {
				if live["kind"] != "CronJob" || driftObjectAt(live, "metadata")["name"] != "gt-csr-approver" {
					return
				}
				driftObjectAt(live, "spec")["schedule"] = "0 0 * * *"
			},
		},
		{
			name:     "a registry prune CronJob whose --if-older-than differs",
			resource: "cronjob/" + registryPruneCronJob,
			path: "spec.jobTemplate.spec.template.spec.containers[name=" + registryPruneContainer +
				"].args[" + strconv.Itoa(olderIdx) + "]",
			rendered: func(k8sdaemon.Manifests) any { return pruneArgs[olderIdx] },
			observed: func(k8sdaemon.Manifests) any { return "1h" },
			mutate: func(t *testing.T, live map[string]any) {
				if live["kind"] != "CronJob" || driftObjectAt(live, "metadata")["name"] != registryPruneCronJob {
					return
				}
				driftCronJobContainer(t, live, registryPruneContainer)["args"].([]any)[olderIdx] = "1h"
			},
		},
		{
			name:     "a hand-applied CronJob whose command differs",
			resource: "cronjob/gt-csr-approver", path: "spec.jobTemplate.spec.template.spec.containers[name=approve].command[0]",
			rendered: func(k8sdaemon.Manifests) any { return "gt" }, observed: func(k8sdaemon.Manifests) any { return "other" },
			mutate: func(t *testing.T, live map[string]any) {
				if live["kind"] != "CronJob" || driftObjectAt(live, "metadata")["name"] != "gt-csr-approver" {
					return
				}
				driftCronJobContainer(t, live, "approve")["command"] = []any{"other"}
			},
		},
		{
			name:     "a hand-applied CronJob whose deadline differs",
			resource: "cronjob/gt-csr-approver", path: "spec.startingDeadlineSeconds",
			rendered: func(k8sdaemon.Manifests) any { return 120 }, observed: func(k8sdaemon.Manifests) any { return 60 },
			mutate: func(_ *testing.T, live map[string]any) {
				if live["kind"] != "CronJob" || driftObjectAt(live, "metadata")["name"] != "gt-csr-approver" {
					return
				}
				driftObjectAt(live, "spec")["startingDeadlineSeconds"] = 60
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, out, town := driftEveryObjectSeams(t)
			if tc.literal != nil {
				build := d.render.build
				d.render.build = func(v k8sdaemon.Values) (k8sdaemon.Manifests, error) {
					m, err := build(v)
					if err == nil {
						tc.literal(&m)
					}
					return m, err
				}
			}
			m := driftTestRendered(t, d, driftTestFlags(t, town))
			d.kubectl = driftAnswering(t, m, tc.mutate)
			err := runClusterDrift(context.Background(), d)
			if got := driftExit(err); got != 1 {
				t.Fatalf("exit = %d, want 1 (err: %v); printed:\n%s", got, err, out.String())
			}
			wantLines := []string{tc.resource + ": " + driftWantDifference(t, tc.path, tc.rendered(m), tc.observed(m))}
			wantLines = append(wantLines, driftSecretLines(t)...)
			if got := driftLines(out); !slices.Equal(got, wantLines) {
				t.Errorf("printed\n%q\nwant\n%q", got, wantLines)
			}
		})
	}
}

// TestClusterShapeDriftObjectsRefusesAnObjectItCannotRead holds each namespaced
// kind the cluster does not answer for to the unreadable exit status, naming the
// object, never 0 or 1 (gt-03u02a).
func TestClusterShapeDriftObjectsRefusesAnObjectItCannotRead(t *testing.T) {
	t.Parallel()
	for _, resource := range []string{
		"service/" + k8sdaemon.DashboardName,
		"persistentvolumeclaim/" + k8sdaemon.TownStateClaim,
		"serviceaccount/" + k8sdaemon.ServiceAccountName,
		"cronjob/" + k8sdaemon.TrackerBackupName,
	} {
		t.Run(resource, func(t *testing.T) {
			t.Parallel()
			d, out, town := driftEveryObjectSeams(t)
			answer := driftAnswering(t, driftTestRendered(t, d, driftTestFlags(t, town)), nil)
			d.kubectl = func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
				if len(args) > 1 && args[1] == resource {
					// kubectl's status for an object the cluster does not hold.
					return "", 1, nil
				}
				return answer(ctx, dir, env, name, args...)
			}
			err := runClusterDrift(context.Background(), d)
			if got := driftExit(err); got != driftExitUnreadable {
				t.Fatalf("exit = %d, want %d (err: %v); printed:\n%s", got, driftExitUnreadable, err, out.String())
			}
			if want := "the live " + resource + " could not be read"; !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not hold %q", err, want)
			}
			if got := driftLines(out); got != nil {
				t.Errorf("printed %q beside the refusal, want nothing", got)
			}
		})
	}
}

// driftCronJobContainer returns the named container of a live CronJob's pod template.
func driftCronJobContainer(t *testing.T, live map[string]any, name string) map[string]any {
	t.Helper()
	for _, entry := range driftObjectAt(live, "spec", "jobTemplate", "spec", "template", "spec")["containers"].([]any) {
		if container, ok := entry.(map[string]any); ok && container["name"] == name {
			return container
		}
	}
	t.Fatalf("the live CronJob has no container %q", name)
	return nil
}

// driftPruneIfOlderThan locates the value after --if-older-than in the embedded
// registry prune manifest's args, so the row follows the manifest's argument
// layout rather than a fixed index.
func driftPruneIfOlderThan(t *testing.T) ([]any, int) {
	t.Helper()
	for file, raw := range k8s.HandAppliedCronJobDocs() {
		parsed, err := parsePolicyFile(file, raw)
		if err != nil {
			t.Fatalf("reading the embedded CronJob documents: %v", err)
		}
		for _, doc := range parsed {
			if doc.name != registryPruneCronJob {
				continue
			}
			args := driftCronJobContainer(t, doc.body, registryPruneContainer)["args"].([]any)
			for i, arg := range args {
				if arg == "--if-older-than" && i+1 < len(args) {
					return args, i + 1
				}
			}
			t.Fatal("the registry prune args hold no --if-older-than with a value")
		}
	}
	t.Fatalf("the embedded CronJob documents hold no %s", registryPruneCronJob)
	return nil, -1
}

// TestClusterShapeDriftObjectsNeverPrintsAValue holds a Service port and a claim
// request that differ to lines naming the path and a fingerprint of each side,
// with neither the rendered nor the live value anywhere in the output
// (gt-03u02a).
func TestClusterShapeDriftObjectsNeverPrintsAValue(t *testing.T) {
	t.Parallel()
	d, out, town := driftEveryObjectSeams(t)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	renderedPort := m.DashboardService.Spec.Ports[0].Port
	renderedStorage := m.TownStateClaim.Spec.Resources.Requests["storage"]
	d.kubectl = driftAnswering(t, m, func(_ *testing.T, live map[string]any) {
		switch live["kind"] {
		case "Service":
			if live["metadata"].(map[string]any)["name"] == k8sdaemon.DashboardName {
				driftObjectAt(live, "spec")["ports"].([]any)[0].(map[string]any)["port"] = 9100
			}
		case "PersistentVolumeClaim":
			if live["metadata"].(map[string]any)["name"] == k8sdaemon.TownStateClaim {
				driftObjectAt(live, "spec", "resources", "requests")["storage"] = "64Gi"
			}
		}
	})
	err := runClusterDrift(context.Background(), d)
	if got := driftExit(err); got != 1 {
		t.Fatalf("exit = %d, want 1 (err: %v); printed:\n%s", got, err, out.String())
	}
	// The compare also prints the not-compared line for the embedded Secret,
	// which is not a difference.
	notCompared := driftSecretLines(t)
	lines := slices.DeleteFunc(driftLines(out), func(line string) bool {
		return slices.Contains(notCompared, line)
	})
	if len(lines) != 2 {
		t.Fatalf("printed %d lines, want the two differences:\n%s", len(lines), out.String())
	}
	for _, line := range lines {
		if !driftLineShape.MatchString(line) {
			t.Errorf("line %q is not its path and a fingerprint of each side", line)
		}
	}
	// A value is printed with a space before it; a fingerprint carries none, so
	// this holds whichever fingerprint the sides hash to.
	for _, value := range []string{" 9100", " " + strconv.Itoa(int(renderedPort)), "64Gi", renderedStorage} {
		if strings.Contains(out.String(), value) {
			t.Errorf("printed the value %q, want paths and fingerprints only:\n%s", value, out.String())
		}
	}
}
