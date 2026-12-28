package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/deploy/k8s"
	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	forgejorunner "github.com/steveyegge/gastown/deploy/k8s/forgejo-runner"
	k8speopleeater "github.com/steveyegge/gastown/deploy/k8s/peopleeater"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/update"
)

// driftTestSeams is a drift run's host: a town holding the recorded flags, a repo
// holding the values file and the secrets manifest, and the render's own steps
// over them. adjust edits the flags before they are recorded. The caller wires
// kubectl, the only read the run makes of a cluster.
func driftTestSeams(t *testing.T, adjust func(*clusterRenderFlags)) (clusterDriftDeps, *bytes.Buffer, string) {
	t.Helper()
	town := clusterRenderTestTown(t)
	flags := clusterRenderFixture(t)
	if adjust != nil {
		adjust(&flags)
	}
	if err := saveRenderFlags(renderFlagsPathIn(town), flags); err != nil {
		t.Fatalf("recording the render flags: %v", err)
	}
	out := &bytes.Buffer{}
	return clusterDriftDeps{
		render:        clusterRenderDepsAt(t, town, io.Discard),
		runner:        testRunnerDriftTargets,
		policyTargets: policyDriftTargets,
		cronJobs:      handAppliedCronJobTargets,
		staticObjects: k8s.Static,
		forgejo:       func() ([]map[string]any, error) { return nil, nil },
		exceptions:    func() []byte { return k8s.DriftExceptionsYAML },
		now:           driftExceptionsNow,
		out:           out,
	}, out, town
}

// driftTestFlags is the flag set the run reads back from the town.
func driftTestFlags(t *testing.T, town string) clusterRenderFlags {
	t.Helper()
	flags, ok, err := loadRenderFlags(renderFlagsPathIn(town))
	if err != nil || !ok {
		t.Fatalf("reading the recorded flags: ok=%v, err=%v", ok, err)
	}
	return flags
}

// driftTestRendered is the manifests the run's own flags render, which each live
// answer starts from.
func driftTestRendered(t *testing.T, d clusterDriftDeps, flags clusterRenderFlags) k8sdaemon.Manifests {
	t.Helper()
	v, _, _, err := clusterRenderValues(d.render, flags, d.render.findTown)
	if err != nil {
		t.Fatalf("building the Values: %v", err)
	}
	m, err := d.render.build(v)
	if err != nil {
		t.Fatalf("rendering the manifests: %v", err)
	}
	return m
}

// driftAnswering answers each kubectl read with the live form of the object the
// run rendered, then applies mutate to each object the flags render. The
// runners' objects come from the checked-in values with the test labels, as the
// run's own render does, and carry no mutation, since a case's mutation names a
// flag-rendered object.
func driftAnswering(t *testing.T, m k8sdaemon.Manifests, mutate func(*testing.T, map[string]any)) update.RunFunc {
	t.Helper()
	// objects answers each read from the object rendered or embedded under the
	// resource the compare reads and the namespace it reads it in: two static
	// objects may share a name in different namespaces (the deployer-ops Role in
	// gt and forgejo), so a resource alone would let one answer the other's read.
	objects := map[string]any{}
	put := func(resource, namespace string, object any) {
		objects[resource+"\x00"+namespace] = object
	}
	for resource, deployment := range map[string]k8sdaemon.Deployment{
		"deployment/" + k8sdaemon.Name:          m.Deployment,
		"deployment/" + k8sdaemon.DashboardName: m.DashboardDeployment,
		"deployment/" + k8sdaemon.TrackerName:   m.TrackerDeployment,
		"deployment/" + k8sdaemon.BdGatewayName: m.BdGatewayDeployment,
	} {
		if deployment.Kind != "" {
			put(resource, deployment.Metadata.Namespace, deployment)
		}
	}
	// The Services, the claims, the ServiceAccount and the backup CronJob are
	// named here rather than derived from the run's target list, so the answer
	// does not follow a kind the compare forgets to read.
	for resource, service := range map[string]k8sdaemon.Service{
		"service/" + k8sdaemon.ForgejoName:       m.ForgejoService,
		"service/" + k8sdaemon.DashboardName:     m.DashboardService,
		"service/" + k8sdaemon.TrackerName:       m.TrackerService,
		"service/" + k8sdaemon.BdGatewayName:     m.BdGatewayService,
		"service/" + k8sdaemon.BdGatewayPushName: m.BdGatewayPushService,
	} {
		if service.Kind != "" {
			put(resource, service.Metadata.Namespace, service)
		}
	}
	for resource, claim := range map[string]k8sdaemon.PersistentVolumeClaim{
		"persistentvolumeclaim/" + k8sdaemon.TownStateClaim:          m.TownStateClaim,
		"persistentvolumeclaim/" + k8sdaemon.LandingWorkClaim:        m.LandingWorkClaim,
		"persistentvolumeclaim/" + k8sdaemon.TrackerBackupClaim:      m.TrackerBackupClaim,
		"persistentvolumeclaim/" + k8sdaemon.BdGatewayWorkspaceClaim: m.BdGatewayClaim,
		"persistentvolumeclaim/" + k8sdaemon.BdGatewayLogClaim:       m.BdGatewayLogClaim,
	} {
		if claim.Kind != "" {
			put(resource, claim.Metadata.Namespace, claim)
		}
	}
	if m.DoltBackupClaim != nil {
		put("persistentvolumeclaim/"+k8sdaemon.DoltBackupClaim, m.DoltBackupClaim.Metadata.Namespace, *m.DoltBackupClaim)
	}
	if m.ServiceAccount.Kind != "" {
		put("serviceaccount/"+k8sdaemon.ServiceAccountName, m.ServiceAccount.Metadata.Namespace, m.ServiceAccount)
	}
	if m.TrackerBackupCronJob.Kind != "" {
		put("cronjob/"+k8sdaemon.TrackerBackupName, m.TrackerBackupCronJob.Metadata.Namespace, m.TrackerBackupCronJob)
	}
	// The hand-applied admission and RBAC objects are answered from the embedded
	// documents, as the run's own compare reads them, so a case starts from a
	// cluster in step (gt-aar839).
	policyTargets, err := policyDriftTargets()
	if err != nil {
		t.Fatalf("reading the embedded admission and RBAC documents: %v", err)
	}
	for _, target := range policyTargets {
		put(target.resource, target.namespace, target.object)
	}
	cronJobTargets, err := cronJobDriftTargetsFrom(k8s.HandAppliedCronJobDocs())
	if err != nil {
		t.Fatalf("reading the embedded CronJob documents: %v", err)
	}
	for _, target := range cronJobTargets {
		put(target.resource, target.namespace, target.object)
	}
	// Every other static object is answered from its embedded document too, so
	// a case starts from a cluster in step (gt-w6g6ok).
	staticTargets, _, err := staticObjectTargets(driftStaticSet(t), policyTargetsCovered)
	if err != nil {
		t.Fatalf("building the static objects' targets: %v", err)
	}
	for _, target := range staticTargets {
		put(target.resource, target.namespace, target.object)
	}

	runnerTargets, err := testRunnerDriftTargets()
	if err != nil {
		t.Fatalf("rendering the runners: %v", err)
	}
	runner := map[string]any{}
	for _, target := range runnerTargets {
		runner[target.resource+"\x00"+target.namespace] = target.object
	}
	return func(_ context.Context, _ string, _ []string, name string, args ...string) (string, int, error) {
		if name != "kubectl" {
			t.Fatalf("ran %q, want kubectl", name)
		}
		if len(args) < 2 || args[0] != "get" || args[len(args)-1] != "json" {
			t.Fatalf("ran kubectl %q, want a get with -o json", args)
		}
		namespace := ""
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-n" {
				namespace = args[i+1]
			}
		}
		key := args[1] + "\x00" + namespace
		if object, ok := runner[key]; ok {
			return driftLiveAnswer(t, object, nil), 0, nil
		}
		object, ok := objects[key]
		if !ok {
			t.Fatalf("kubectl read %q in namespace %q, which the run did not render", args[1], namespace)
		}
		return driftLiveAnswer(t, object, mutate), 0, nil
	}
}

// driftNoRead is the kubectl runner of a run that must refuse before it reads the
// cluster: a read is the test's failure.
func driftNoRead(t *testing.T) update.RunFunc {
	return func(context.Context, string, []string, string, ...string) (string, int, error) {
		t.Fatal("read the cluster before refusing an input it could not read")
		return "", 0, nil
	}
}

// driftLiveAnswer returns the rendered object as kubectl reports the live one: a
// JSON round trip, so its numbers are float64 as encoding/json makes them, plus
// the fields and defaults the API server adds, then mutate.
func driftLiveAnswer(t *testing.T, rendered any, mutate func(*testing.T, map[string]any)) string {
	t.Helper()
	live := driftDecodedObject(t, rendered)
	driftServerFields(live)
	if mutate != nil {
		mutate(t, live)
	}
	encoded, err := json.Marshal(live)
	if err != nil {
		t.Fatalf("encoding the live answer: %v", err)
	}
	return string(encoded)
}

// driftDecodedObject decodes a rendered object to the field tree
// encoding/json makes of the same object.
func driftDecodedObject(t *testing.T, rendered any) map[string]any {
	t.Helper()
	var body bytes.Buffer
	if err := k8sdaemon.YAML(&body, rendered); err != nil {
		t.Fatalf("encoding the rendered object: %v", err)
	}
	var decoded map[string]any
	if err := yaml.Unmarshal(body.Bytes(), &decoded); err != nil {
		t.Fatalf("decoding the rendered object: %v", err)
	}
	encoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("encoding the rendered Deployment as JSON: %v", err)
	}
	var live map[string]any
	if err := json.Unmarshal(encoded, &live); err != nil {
		t.Fatalf("decoding the rendered Deployment as JSON: %v", err)
	}
	return live
}

// driftServerFields adds what the API server fills in after the render is
// applied: the metadata it stamps, the defaults it sets, and a status. A
// ConfigMap or a ServiceAccount gets only the metadata, since the server sets no
// other field on it, and an ExternalName Service gets no cluster IP.
func driftServerFields(live map[string]any) {
	metadata := driftObjectAt(live, "metadata")
	metadata["resourceVersion"] = "12345"
	metadata["uid"] = "5d0e6a2c-0000-4000-8000-000000000000"
	metadata["creationTimestamp"] = "2026-11-15T10:00:00Z"
	switch live["kind"] {
	case "Deployment":
		driftDeploymentServerFields(live, metadata)
	case "Service":
		driftServiceServerFields(live)
	case "PersistentVolumeClaim":
		driftClaimServerFields(live)
	case "CronJob":
		driftCronJobServerFields(live)
	}
}

// driftDeploymentServerFields adds the metadata and pod-template fields a
// Deployment gains: the generation, the defaulted pod fields and a status.
func driftDeploymentServerFields(live map[string]any, metadata map[string]any) {
	metadata["generation"] = 4
	driftObjectAt(metadata, "annotations")["deployment.kubernetes.io/revision"] = "4"

	templateMeta := driftTemplateMeta(live)
	templateMeta["creationTimestamp"] = nil
	driftObjectAt(templateMeta, "annotations")[restartedAtAnnotation] = "2026-11-15T10:30:00Z"

	podSpec := driftPodSpec(live)
	podSpec["dnsPolicy"] = "ClusterFirst"
	podSpec["restartPolicy"] = "Always"
	// The server defaults the grace period only when the render names none, as
	// the daemon's render does; the runner's names its own.
	if _, named := podSpec["terminationGracePeriodSeconds"]; !named {
		podSpec["terminationGracePeriodSeconds"] = 30
	}

	spec := driftObjectAt(live, "spec")
	spec["progressDeadlineSeconds"] = 600
	spec["revisionHistoryLimit"] = 10

	for _, entry := range driftPodContainers(live) {
		container := entry.(map[string]any)
		container["terminationMessagePath"] = "/dev/termination-log"
		container["imagePullPolicy"] = "IfNotPresent"
	}
	live["status"] = map[string]any{"readyReplicas": float64(1)}
}

// driftServiceServerFields adds the fields a Service gains: the cluster IP the
// API server assigns, which an ExternalName Service does not get, and the
// defaults it sets on the ports and the session.
func driftServiceServerFields(live map[string]any) {
	spec := driftObjectAt(live, "spec")
	if spec["type"] != "ExternalName" {
		spec["clusterIP"] = "10.43.0.17"
		spec["clusterIPs"] = []any{"10.43.0.17"}
		spec["ipFamilies"] = []any{"IPv4"}
		spec["ipFamilyPolicy"] = "SingleStack"
		spec["internalTrafficPolicy"] = "Cluster"
	}
	spec["sessionAffinity"] = "None"
	ports, ok := spec["ports"].([]any)
	if !ok {
		return
	}
	for _, entry := range ports {
		port, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		// The server copies an unnamed targetPort from the port.
		port["targetPort"] = port["port"]
	}
}

// driftClaimServerFields adds the fields a claim gains: the volume the
// controller bound to it, and the status it reports.
func driftClaimServerFields(live map[string]any) {
	spec := driftObjectAt(live, "spec")
	spec["volumeName"] = "pvc-0f0e0d0c-0000-4000-8000-000000000000"
	spec["volumeMode"] = "Filesystem"
	live["status"] = map[string]any{"phase": "Bound", "accessModes": []any{"ReadWriteOnce"}}
}

// driftCronJobServerFields adds the fields a CronJob's job template gains: the
// pod defaults the server sets, and a status.
func driftCronJobServerFields(live map[string]any) {
	template := driftObjectAt(live, "spec", "jobTemplate", "spec", "template")
	driftObjectAt(template, "metadata")["creationTimestamp"] = nil
	podSpec := driftObjectAt(template, "spec")
	podSpec["dnsPolicy"] = "ClusterFirst"
	if _, named := podSpec["terminationGracePeriodSeconds"]; !named {
		podSpec["terminationGracePeriodSeconds"] = 30
	}
	live["status"] = map[string]any{"active": []any{}}
}

// driftObjectAt walks decoded objects by key, making each one it passes through,
// so the fixture can add a field the render left out.
func driftObjectAt(root map[string]any, keys ...string) map[string]any {
	current := root
	for _, key := range keys {
		next, ok := current[key].(map[string]any)
		if !ok {
			next = map[string]any{}
			current[key] = next
		}
		current = next
	}
	return current
}

// driftExit is the process status a finished run leaves: 0 for no error, else the
// code the command maps its error to.
func driftExit(err error) int {
	if err == nil {
		return 0
	}
	return exitCodeForError(err)
}

// driftLines splits what a run printed into its lines.
func driftLines(out *bytes.Buffer) []string {
	var lines []string
	for _, line := range strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// driftNameBdImage rewrites the repo's values file to name a bd image, so a render
// of the flags builds the bd gateway.
func driftNameBdImage(t *testing.T, town string) {
	t.Helper()
	dir := driftTestFlags(t, town).dir
	if err := imagevalues.Write(imagevalues.PathIn(dir), imagevalues.Values{
		Daemon:  clusterRenderDaemonDigest,
		Polecat: clusterRenderDaemonDigest,
		Commit:  strings.Repeat("a", 40),
		Bd:      "registry.example.test/gastown-bd@sha256:" + strings.Repeat("3", 64),
	}); err != nil {
		t.Fatalf("writing the values file with a bd image: %v", err)
	}
}

// driftFourDeploymentSeams is a drift host whose flags render the dashboard,
// trackerd and the bd gateway beside the daemon, so a run has four Deployments to
// read.
func driftFourDeploymentSeams(t *testing.T) (clusterDriftDeps, *bytes.Buffer, string) {
	t.Helper()
	return driftControlObjectSeams(t, nil)
}

// driftEveryObjectSeams is driftFourDeploymentSeams with the tracker backup
// rendered too, so the run reads every namespaced object a control-cluster render
// builds: the Services, the claims, the ServiceAccount and the CronJob beside the
// four Deployments.
func driftEveryObjectSeams(t *testing.T) (clusterDriftDeps, *bytes.Buffer, string) {
	t.Helper()
	return driftControlObjectSeams(t, func(f *clusterRenderFlags) {
		f.trackerBackup = true
		f.trackerBackupImage = "registry.example.test/postgres@sha256:" + strings.Repeat("4", 64)
	})
}

// driftControlObjectSeams renders the dashboard, trackerd and the bd gateway,
// then applies adjust to the flags.
func driftControlObjectSeams(t *testing.T, adjust func(*clusterRenderFlags)) (clusterDriftDeps, *bytes.Buffer, string) {
	t.Helper()
	d, out, town := driftTestSeams(t, func(f *clusterRenderFlags) {
		f.dashboard = true
		f.tracker = true
		f.trackerDSNSecret = "gt-trackerd-dsn"
		f.proxyImage = clusterRenderDaemonDigest
		f.hostGateway = "192.168.64.1"
		f.bdGatewayTokenSecret = "bd-gateway-tokens"
		// The bd image renders the push URL, which needs the operator's
		// attestation that the Service admission policy is applied.
		f.bdGatewayServicePolicyApplied = true
		if adjust != nil {
			adjust(f)
		}
	})
	driftNameBdImage(t, town)
	return d, out, town
}

// driftRecordReads wraps answer so each Deployment the run asks kubectl for is
// kept, in the order it asks.
func driftRecordReads(answer update.RunFunc, reads *[]string) update.RunFunc {
	return func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		if len(args) > 1 {
			*reads = append(*reads, args[1])
		}
		return answer(ctx, dir, env, name, args...)
	}
}

// TestTownClusterDriftComparesTrackerdAndTheBdGateway holds a render of the
// dashboard, trackerd and the bd gateway to four live reads by name, and a gateway
// difference to a line naming deployment/bd-gateway and its JSON path.
func TestTownClusterDriftComparesTrackerdAndTheBdGateway(t *testing.T) {
	t.Parallel()
	d, out, town := driftFourDeploymentSeams(t)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	var reads []string
	d.kubectl = driftRecordReads(driftAnswering(t, m, func(_ *testing.T, live map[string]any) {
		if live["kind"] != "Deployment" || live["metadata"].(map[string]any)["name"] != k8sdaemon.BdGatewayName {
			return
		}
		// The cluster has not rolled yet: it still runs Recreate, with no rollingUpdate.
		strategy := driftObjectAt(live, "spec", "strategy")
		strategy["type"] = "Recreate"
		delete(strategy, "rollingUpdate")
	}), &reads)
	err := runClusterDrift(context.Background(), d)
	if got := driftExit(err); got != 1 {
		t.Fatalf("exit = %d, want 1 (err: %v); printed:\n%s", got, err, out.String())
	}
	wantReads := []string{
		"deployment/" + k8sdaemon.Name,
		"deployment/" + k8sdaemon.DashboardName,
		"deployment/" + k8sdaemon.TrackerName,
		"deployment/" + k8sdaemon.BdGatewayName,
		"deployment/" + forgejorunner.Name,
		"configmap/" + forgejorunner.Name + "-config",
		"deployment/" + forgejorunner.Name + "-aux",
		"configmap/" + forgejorunner.Name + "-aux-config",
		"service/" + k8sdaemon.ForgejoName,
		"service/" + k8sdaemon.DashboardName,
		"service/" + k8sdaemon.TrackerName,
		"service/" + k8sdaemon.BdGatewayName,
		"service/" + k8sdaemon.BdGatewayPushName,
		"persistentvolumeclaim/" + k8sdaemon.TownStateClaim,
		"persistentvolumeclaim/" + k8sdaemon.LandingWorkClaim,
		"persistentvolumeclaim/" + k8sdaemon.DoltBackupClaim,
		"persistentvolumeclaim/" + k8sdaemon.BdGatewayWorkspaceClaim,
		"persistentvolumeclaim/" + k8sdaemon.BdGatewayLogClaim,
		"serviceaccount/" + k8sdaemon.ServiceAccountName,
	}
	wantReads = append(wantReads, driftPolicyReads(t)...)
	wantReads = append(wantReads, driftStaticReads(t)...)
	wantReads = append(wantReads, "cronjob/gt-csr-approver", "cronjob/gt-registry-prune")
	if !slices.Equal(reads, wantReads) {
		t.Errorf("read %q, want %q", reads, wantReads)
	}
	// The render rolls the gateway; the cluster still holds the Recreate it ran before.
	gateway := "deployment/" + k8sdaemon.BdGatewayName + ": "
	wantLines := []string{
		gateway + driftWantAbsent(t, "spec.strategy.rollingUpdate", map[string]any{"maxUnavailable": 0, "maxSurge": 1}),
		gateway + driftWantDifference(t, "spec.strategy.type", "RollingUpdate", "Recreate"),
	}
	wantLines = append(wantLines, driftSecretLines(t)...)
	if got := driftLines(out); !slices.Equal(got, wantLines) {
		t.Errorf("printed\n%q\nwant\n%q", got, wantLines)
	}
}

// TestTownClusterDriftDefaultsAnEmptyRecordedGatewayTokenSecret: a recorded flag
// set whose bd-gateway token Secret is empty renders the gateway with the default
// Secret, so the drift does not refuse, and a recorded name still wins over it.
func TestTownClusterDriftDefaultsAnEmptyRecordedGatewayTokenSecret(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		recorded string
		want     string
	}{
		{name: "an empty recorded Secret renders the default", want: defaultBdGatewayTokenSecret},
		{name: "a recorded Secret wins over the default", recorded: "ops-gateway-tokens", want: "ops-gateway-tokens"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, out, town := driftControlObjectSeams(t, func(f *clusterRenderFlags) {
				f.bdGatewayTokenSecret = tc.recorded
			})
			flags := driftTestFlags(t, town)
			if flags.bdGatewayTokenSecret != tc.recorded {
				t.Fatalf("the recorded flags name the Secret %q, want %q", flags.bdGatewayTokenSecret, tc.recorded)
			}
			m := driftTestRendered(t, d, flags)
			if got := driftGatewayTokenSecret(t, m.BdGatewayDeployment); got != tc.want {
				t.Errorf("the rendered gateway mounts the Secret %q, want %q", got, tc.want)
			}
			d.kubectl = driftAnswering(t, m, nil)
			if err := runClusterDrift(context.Background(), d); err != nil {
				t.Fatalf("exit = %d, want 0 (err: %v); printed:\n%s", driftExit(err), err, out.String())
			}
		})
	}
}

// driftGatewayTokenSecret is the Secret the gateway Deployment mounts its tokens
// from; a gateway with no such volume fails the test.
func driftGatewayTokenSecret(t *testing.T, gateway k8sdaemon.Deployment) string {
	t.Helper()
	for _, vol := range gateway.Spec.Template.Spec.Volumes {
		if vol.Name == liveBdGatewayTokenSecretVolume && vol.Secret != nil {
			return vol.Secret.SecretName
		}
	}
	t.Fatalf("the gateway Deployment mounts no %q volume", liveBdGatewayTokenSecretVolume)
	return ""
}

// TestTownClusterDriftStaticComparesAPriorityClassThroughTheCompare holds the
// embedded static set through the whole compare: a PriorityClass whose live
// value differs is reported by kind, name and path with exit 1, and one the
// cluster does not hold reports every field its document names as absent with
// exit 1, since the compare exists to notice that the apply never made it
// (gt-w6g6ok).
func TestTownClusterDriftStaticComparesAPriorityClassThroughTheCompare(t *testing.T) {
	t.Parallel()
	const resource = "priorityclass/gt-control-plane"
	t.Run("a live value that differs", func(t *testing.T) {
		t.Parallel()
		d, out, town := driftTestSeams(t, nil)
		m := driftTestRendered(t, d, driftTestFlags(t, town))
		d.kubectl = driftAnswering(t, m, func(t *testing.T, live map[string]any) {
			t.Helper()
			if live["kind"] != "PriorityClass" || driftObjectAt(live, "metadata")["name"] != "gt-control-plane" {
				return
			}
			live["value"] = float64(1)
		})
		err := runClusterDrift(context.Background(), d)
		if got := driftExit(err); got != 1 {
			t.Fatalf("exit = %d, want 1 (err: %v); printed:\n%s", got, err, out.String())
		}
		wantLines := []string{resource + ": " + driftWantDifference(t, "value", 1000000, float64(1))}
		wantLines = append(wantLines, driftSecretLines(t)...)
		if got := driftLines(out); !slices.Equal(got, wantLines) {
			t.Errorf("printed\n%q\nwant\n%q", got, wantLines)
		}
	})
	t.Run("a live object the cluster does not hold", func(t *testing.T) {
		t.Parallel()
		d, out, town := driftTestSeams(t, nil)
		answer := driftAnswering(t, driftTestRendered(t, d, driftTestFlags(t, town)), nil)
		d.kubectl = func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
			if len(args) > 1 && args[1] == resource {
				// kubectl's --ignore-not-found answer for an object it does not hold.
				return "", 0, nil
			}
			return answer(ctx, dir, env, name, args...)
		}
		err := runClusterDrift(context.Background(), d)
		if got := driftExit(err); got != 1 {
			t.Fatalf("exit = %d, want 1 (err: %v); printed:\n%s", got, err, out.String())
		}
		notCompared := driftSecretLines(t)
		absent := 0
		for _, line := range driftLines(out) {
			if slices.Contains(notCompared, line) {
				continue
			}
			if !strings.HasPrefix(line, resource+": ") || !strings.HasSuffix(line, "observed absent"+driftHiddenMarker) {
				t.Errorf("line %q does not name %s's field as absent", line, resource)
			}
			absent++
		}
		if absent == 0 {
			t.Errorf("printed %q, want a line for each field the PriorityClass names", driftLines(out))
		}
	})
}

// TestTownClusterDriftRefusesATrackerdOrGatewayTheClusterDoesNotHold holds a
// Deployment the render builds and the cluster does not hold to the unreadable
// exit status, never 0 or 1.
func TestTownClusterDriftRefusesATrackerdOrGatewayTheClusterDoesNotHold(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		resource string
	}{
		{name: "the bd gateway is absent", resource: "deployment/" + k8sdaemon.BdGatewayName},
		{name: "trackerd is absent", resource: "deployment/" + k8sdaemon.TrackerName},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, out, town := driftFourDeploymentSeams(t)
			answer := driftAnswering(t, driftTestRendered(t, d, driftTestFlags(t, town)), nil)
			d.kubectl = func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
				if len(args) > 1 && args[1] == tc.resource {
					// kubectl's status for a Deployment the cluster does not hold.
					return "", 1, nil
				}
				return answer(ctx, dir, env, name, args...)
			}
			err := runClusterDrift(context.Background(), d)
			if got := driftExit(err); got != driftExitUnreadable {
				t.Fatalf("exit = %d, want %d (err: %v); printed:\n%s", got, driftExitUnreadable, err, out.String())
			}
			if want := "the live " + tc.resource + " could not be read"; !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not hold %q", err, want)
			}
			if got := driftLines(out); got != nil {
				t.Errorf("printed %q beside the refusal, want nothing", got)
			}
		})
	}
}

// TestTownClusterDriftReadsOnlyTheObjectsTheFlagsRender holds flags that render
// no trackerd, no backup and no bd gateway to the objects a render of the daemon
// and the dashboard builds: their Deployments and Services, the daemon's claims,
// the ServiceAccount, the runner the control values always render, and the
// hand-applied admission and RBAC objects the embedded documents name.
func TestTownClusterDriftReadsOnlyTheObjectsTheFlagsRender(t *testing.T) {
	t.Parallel()
	d, out, town := driftTestSeams(t, func(f *clusterRenderFlags) { f.dashboard = true })
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	var reads []string
	d.kubectl = driftRecordReads(driftAnswering(t, m, nil), &reads)
	err := runClusterDrift(context.Background(), d)
	if got := driftExit(err); got != 0 {
		t.Fatalf("exit = %d, want 0 (err: %v); printed:\n%s", got, err, out.String())
	}
	wantReads := []string{
		"deployment/" + k8sdaemon.Name,
		"deployment/" + k8sdaemon.DashboardName,
		"deployment/" + forgejorunner.Name,
		"configmap/" + forgejorunner.Name + "-config",
		"deployment/" + forgejorunner.Name + "-aux",
		"configmap/" + forgejorunner.Name + "-aux-config",
		"service/" + k8sdaemon.ForgejoName,
		"service/" + k8sdaemon.DashboardName,
		"persistentvolumeclaim/" + k8sdaemon.TownStateClaim,
		"persistentvolumeclaim/" + k8sdaemon.LandingWorkClaim,
		"persistentvolumeclaim/" + k8sdaemon.DoltBackupClaim,
		"serviceaccount/" + k8sdaemon.ServiceAccountName,
	}
	wantReads = append(wantReads, driftPolicyReads(t)...)
	wantReads = append(wantReads, driftStaticReads(t)...)
	wantReads = append(wantReads, "cronjob/gt-csr-approver", "cronjob/gt-registry-prune")
	if !slices.Equal(reads, wantReads) {
		t.Errorf("read %q, want %q", reads, wantReads)
	}
}

// TestTownClusterDriftReportsOnlyDifferencesThatAreNotAnImageRoll drives the
// command over a live Deployment that differs from the render in the one way a
// case names, and holds the exit status and the printed lines.
func TestTownClusterDriftReportsOnlyDifferencesThatAreNotAnImageRoll(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		adjust    func(*clusterRenderFlags)
		mutate    func(t *testing.T, live map[string]any)
		wantExit  int
		wantLines []string
	}{
		{
			name:   "an image roll and the fields the server fills in, dashboard included",
			adjust: func(f *clusterRenderFlags) { f.dashboard = true },
			mutate: func(t *testing.T, live map[string]any) {
				if live["kind"] != "Deployment" {
					return
				}
				for _, entry := range driftContainers(live) {
					entry.(map[string]any)["image"] = driftDigest("rolled")
				}
				driftObjectAt(driftTemplateMeta(live), "annotations")[k8sdaemon.PolecatImageAnnotation] = driftDigest("polecat-rolled")
			},
			wantExit: 0,
		},
		{
			name: "a differing daemon env var",
			mutate: func(t *testing.T, live map[string]any) {
				if live["kind"] != "Deployment" {
					return
				}
				driftEnvOf(t, driftContainer(t, live, k8sdaemon.Name), "TZ")["value"] = "UTC"
			},
			wantExit: 1,
			wantLines: []string{
				"deployment/daemon: " + driftWantDifference(t, "spec.template.spec.containers[name=daemon].env[name=TZ].value", "America/Chicago", "UTC"),
			},
		},
		{
			name:   "a differing dashboard env var",
			adjust: func(f *clusterRenderFlags) { f.dashboard = true },
			mutate: func(t *testing.T, live map[string]any) {
				if live["kind"] != "Deployment" || live["metadata"].(map[string]any)["name"] != k8sdaemon.DashboardName {
					return
				}
				driftEnvOf(t, driftContainer(t, live, k8sdaemon.DashboardName), "TZ")["value"] = "UTC"
			},
			wantExit: 1,
			wantLines: []string{
				"deployment/dashboard: " + driftWantDifference(t, "spec.template.spec.containers[name=dashboard].env[name=TZ].value", "America/Chicago", "UTC"),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, out, town := driftTestSeams(t, tc.adjust)
			d.kubectl = driftAnswering(t, driftTestRendered(t, d, driftTestFlags(t, town)), tc.mutate)
			err := runClusterDrift(context.Background(), d)
			if got := driftExit(err); got != tc.wantExit {
				t.Fatalf("exit = %d, want %d (err: %v); printed:\n%s", got, tc.wantExit, err, out.String())
			}
			want := append(slices.Clone(tc.wantLines), driftSecretLines(t)...)
			if got := driftLines(out); !slices.Equal(got, want) {
				t.Errorf("printed\n%q\nwant\n%q", got, want)
			}
		})
	}
}

// TestTownClusterDriftRefusesAMissingRecord holds the command to the record being
// required: with no render to compare against there is nothing to report, and
// that is an error, never a clean run.
func TestTownClusterDriftRefusesAMissingRecord(t *testing.T) {
	t.Parallel()
	d, out, town := driftTestSeams(t, nil)
	if err := os.Remove(renderFlagsPathIn(town)); err != nil {
		t.Fatalf("removing the record: %v", err)
	}
	d.kubectl = driftNoRead(t)
	err := runClusterDrift(context.Background(), d)
	if err == nil {
		t.Fatalf("run exited 0 with no recorded flags; printed:\n%s", out.String())
	}
	if want := renderFlagsPathIn(town); !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not name %s", err, want)
	}
	if got := driftLines(out); got != nil {
		t.Errorf("printed %q beside the refusal, want nothing", got)
	}
}

// TestTownClusterDriftRefusesAnUnreadableRecord holds the command to a record it
// cannot decode being an error, never an empty flag set the run renders from.
func TestTownClusterDriftRefusesAnUnreadableRecord(t *testing.T) {
	t.Parallel()
	d, out, town := driftTestSeams(t, nil)
	record := renderFlagsPathIn(town)
	if err := os.WriteFile(record, []byte(`{"unrecorded_flag": true}`), 0o600); err != nil {
		t.Fatalf("writing the record: %v", err)
	}
	d.kubectl = driftNoRead(t)
	err := runClusterDrift(context.Background(), d)
	if err == nil {
		t.Fatalf("run exited 0 on a record it cannot decode; printed:\n%s", out.String())
	}
	if want := "the recorded render flags " + record + " are refused"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not hold %q", err, want)
	}
}

// TestTownClusterDriftRefusesWithoutATown holds the command to refusing before it
// reads anything when the workspace cannot be found.
func TestTownClusterDriftRefusesWithoutATown(t *testing.T) {
	t.Parallel()
	d, out, _ := driftTestSeams(t, nil)
	d.render.findTown = func() (string, error) { return "", errors.New("no workspace here") }
	d.kubectl = driftNoRead(t)
	err := runClusterDrift(context.Background(), d)
	if err == nil {
		t.Fatalf("run exited 0 outside a workspace; printed:\n%s", out.String())
	}
	if want := "not in a Gas Town workspace"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not hold %q", err, want)
	}
}

// TestTownClusterDriftRefusesInputsItCannotRead holds the command to the values
// file and the secrets manifest being read: each missing file is an error naming
// the file, never a render from defaults.
func TestTownClusterDriftRefusesInputsItCannotRead(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		prepare func(t *testing.T, flags clusterRenderFlags)
		want    string
	}{
		{
			name: "the values file is absent",
			prepare: func(t *testing.T, flags clusterRenderFlags) {
				if err := os.Remove(imagevalues.PathIn(flags.dir)); err != nil {
					t.Fatalf("removing the values file: %v", err)
				}
			},
			want: "holds no image pair",
		},
		{
			name: "the secrets manifest is absent",
			prepare: func(t *testing.T, flags clusterRenderFlags) {
				if err := os.Remove(filepath.Join(flags.dir, secretsManifestRelPath)); err != nil {
					t.Fatalf("removing the secrets manifest: %v", err)
				}
			},
			want: "reading the secrets manifest",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, out, town := driftTestSeams(t, nil)
			tc.prepare(t, driftTestFlags(t, town))
			d.kubectl = driftNoRead(t)
			err := runClusterDrift(context.Background(), d)
			if err == nil {
				t.Fatalf("run exited 0 with an input it cannot read; printed:\n%s", out.String())
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not hold %q", err, tc.want)
			}
			var exit *ExitCodeError
			if !errors.As(err, &exit) || exit.Code != driftExitUnreadable {
				t.Errorf("exit for an unread input = %v, want the unreadable status %d", err, driftExitUnreadable)
			}
		})
	}
}

// TestTownClusterDriftRefusesARenderItCannotRead holds the command to a failed
// render, an encoder that refuses and an encoded object that does not decode
// being errors before any cluster read.
func TestTownClusterDriftRefusesARenderItCannotRead(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		damage  func(*clusterDriftDeps)
		wantErr string
	}{
		{
			name: "the build refuses",
			damage: func(d *clusterDriftDeps) {
				d.render.build = func(k8sdaemon.Values) (k8sdaemon.Manifests, error) {
					return k8sdaemon.Manifests{}, errors.New("the image values name no digest")
				}
			},
			wantErr: "cannot render the Deployments to compare",
		},
		{
			name: "the encoder refuses",
			damage: func(d *clusterDriftDeps) {
				d.render.encode = func(io.Writer, any) error { return errors.New("no encoder") }
			},
			wantErr: "cannot be read back",
		},
		{
			name: "the encoded object does not decode",
			damage: func(d *clusterDriftDeps) {
				d.render.encode = func(w io.Writer, _ any) error {
					_, err := io.WriteString(w, "key: [unclosed\n")
					return err
				}
			},
			wantErr: "cannot be read back",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, out, _ := driftTestSeams(t, nil)
			tc.damage(&d)
			d.kubectl = driftNoRead(t)
			err := runClusterDrift(context.Background(), d)
			if err == nil {
				t.Fatalf("run exited 0 on a render it cannot read; printed:\n%s", out.String())
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error %q does not hold %q", err, tc.wantErr)
			}
		})
	}
}

// TestTownClusterDriftRefusesAnUnreadableLiveDeployment holds the command to a
// failed, a nonzero or an unreadable kubectl answer being the unreadable exit
// status, never a cluster in step.
func TestTownClusterDriftRefusesAnUnreadableLiveDeployment(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		answer   func(context.Context, string, []string, string, ...string) (string, int, error)
		wantExit int
		want     string
	}{
		{
			name: "kubectl could not run",
			answer: func(context.Context, string, []string, string, ...string) (string, int, error) {
				return "", -1, errors.New("exec: kubectl: not found")
			},
			wantExit: driftExitUnreadable,
			want:     "reading the live deployment/daemon",
		},
		{
			name: "kubectl exited nonzero",
			answer: func(context.Context, string, []string, string, ...string) (string, int, error) {
				return "", 1, nil
			},
			wantExit: driftExitUnreadable,
			want:     "kubectl exited 1",
		},
		{
			name: "the answer is not JSON",
			answer: func(context.Context, string, []string, string, ...string) (string, int, error) {
				return "<html>", 0, nil
			},
			wantExit: driftExitUnreadable,
			want:     "not a JSON object",
		},
		{
			name: "the answer is a list",
			answer: func(context.Context, string, []string, string, ...string) (string, int, error) {
				return "[]", 0, nil
			},
			wantExit: driftExitUnreadable,
			want:     "not a JSON object",
		},
		{
			name: "the live object has no fields",
			answer: func(context.Context, string, []string, string, ...string) (string, int, error) {
				return "{}", 0, nil
			},
			wantExit: driftExitUnreadable,
			want:     "the live Deployment has no fields",
		},
		{
			name: "the cluster does not hold it",
			answer: func(context.Context, string, []string, string, ...string) (string, int, error) {
				// kubectl's --ignore-not-found answer for an object it does not hold.
				return "", 0, nil
			},
			wantExit: driftExitUnreadable,
			want:     "the cluster does not hold the deployment/daemon",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, out, _ := driftTestSeams(t, nil)
			d.kubectl = tc.answer
			err := runClusterDrift(context.Background(), d)
			if err == nil {
				t.Fatalf("run exited 0 on an unreadable live Deployment; printed:\n%s", out.String())
			}
			if got := driftExit(err); got != tc.wantExit {
				t.Errorf("exit = %d, want %d (err: %v)", got, tc.wantExit, err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not hold %q", err, tc.want)
			}
			if got := driftLines(out); got != nil {
				t.Errorf("printed %q beside the refusal, want nothing", got)
			}
		})
	}
}

// TestTownClusterDriftExits2ForEachInputItCannotRead holds the recorded flags,
// the values file, the render and a live Deployment to the unreadable exit
// status: 2, which says the run never compared, rather than 1, which says it
// compared and found a difference, and never 0.
func TestTownClusterDriftExits2ForEachInputItCannotRead(t *testing.T) {
	t.Parallel()
	cronDoc := func(raw string) func() ([]driftTarget, error) {
		return func() ([]driftTarget, error) {
			return cronJobDriftTargetsFrom(map[string][]byte{"deploy/k8s/test.yaml": []byte(raw)})
		}
	}
	cronErr := func() ([]driftTarget, error) { return nil, errors.New("gone") }
	cases := []struct {
		name    string
		prepare func(t *testing.T, d *clusterDriftDeps, town string)
		want    string
	}{
		{
			name: "the recorded flags are absent",
			prepare: func(t *testing.T, _ *clusterDriftDeps, town string) {
				t.Helper()
				if err := os.Remove(renderFlagsPathIn(town)); err != nil {
					t.Fatalf("removing the record: %v", err)
				}
			},
			want: "no live render has recorded its flags",
		},
		{
			name: "the values file is absent",
			prepare: func(t *testing.T, _ *clusterDriftDeps, town string) {
				t.Helper()
				if err := os.Remove(imagevalues.PathIn(driftTestFlags(t, town).dir)); err != nil {
					t.Fatalf("removing the values file: %v", err)
				}
			},
			want: "holds no image pair",
		},
		{
			// A directory where the file was: os.ReadFile refuses it with EISDIR
			// for every user, where a 0o000 mode is no obstacle to root.
			name: "the values file cannot be read",
			prepare: func(t *testing.T, _ *clusterDriftDeps, town string) {
				t.Helper()
				path := imagevalues.PathIn(driftTestFlags(t, town).dir)
				if err := os.Remove(path); err != nil {
					t.Fatalf("removing the values file: %v", err)
				}
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatalf("making a directory where the values file was: %v", err)
				}
			},
			want: "reading the image values under",
		},
		{
			name: "the render cannot be built",
			prepare: func(t *testing.T, d *clusterDriftDeps, _ string) {
				t.Helper()
				d.render.build = func(k8sdaemon.Values) (k8sdaemon.Manifests, error) {
					return k8sdaemon.Manifests{}, errors.New("the image values name no digest")
				}
			},
			want: "cannot render the Deployments to compare",
		},
		{
			name: "the static set cannot be read",
			prepare: func(t *testing.T, d *clusterDriftDeps, _ string) {
				t.Helper()
				d.staticObjects = func() ([]k8s.StaticObject, error) {
					return nil, errors.New("the embedded set is missing a document")
				}
			},
			want: "cannot read the embedded static set to compare",
		},
		{
			name: "no static objects are wired",
			prepare: func(t *testing.T, d *clusterDriftDeps, _ string) {
				t.Helper()
				d.staticObjects = nil
			},
			want: "no embedded static objects are wired",
		},
		{
			name:    "the embedded CronJob documents cannot be read",
			prepare: func(_ *testing.T, d *clusterDriftDeps, _ string) { d.cronJobs = cronErr },
			want:    "cannot read the embedded CronJob documents to compare",
		},
		{
			name:    "an embedded CronJob document does not parse",
			prepare: func(_ *testing.T, d *clusterDriftDeps, _ string) { d.cronJobs = cronDoc("kind: [") },
			want:    "reading deploy/k8s/test.yaml document 1",
		},
		{
			name: "an embedded CronJob document lacks a compared field",
			prepare: func(_ *testing.T, d *clusterDriftDeps, _ string) {
				d.cronJobs = cronDoc("kind: CronJob\nmetadata: {name: x}")
			},
			want: "does not hold one namespaced CronJob with spec.schedule and spec.suspend",
		},
		{
			name:    "no embedded CronJob targets are wired",
			prepare: func(_ *testing.T, d *clusterDriftDeps, _ string) { d.cronJobs = nil },
			want:    "no embedded CronJob targets are wired",
		},
		{
			name: "the live Deployment cannot be read",
			prepare: func(t *testing.T, d *clusterDriftDeps, _ string) {
				t.Helper()
				d.kubectl = func(context.Context, string, []string, string, ...string) (string, int, error) {
					return "", 1, nil
				}
			},
			want: "kubectl exited 1",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, out, town := driftTestSeams(t, nil)
			d.kubectl = driftNoRead(t)
			tc.prepare(t, &d, town)
			err := runClusterDrift(context.Background(), d)
			if got := driftExit(err); got != driftExitUnreadable {
				t.Fatalf("exit = %d, want %d (err: %v); printed:\n%s", got, driftExitUnreadable, err, out.String())
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not hold %q", err, tc.want)
			}
			if got := driftLines(out); got != nil {
				t.Errorf("printed %q beside the refusal, want nothing", got)
			}
		})
	}
}

func TestTownClusterDriftCronJobsReportsAnAbsentCronJob(t *testing.T) {
	t.Parallel()
	const resource = "cronjob/gt-registry-prune"
	d, out, town := driftTestSeams(t, nil)
	answer := driftAnswering(t, driftTestRendered(t, d, driftTestFlags(t, town)), nil)
	d.kubectl = func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		if len(args) > 1 && args[1] == resource {
			return "", 0, nil
		}
		return answer(ctx, dir, env, name, args...)
	}
	err := runClusterDrift(context.Background(), d)
	if driftExit(err) != 1 || !strings.Contains(out.String(), resource+": ") {
		t.Fatalf("exit = %d (err: %v), printed:\n%s; want %s reported absent", driftExit(err), err, out.String(), resource)
	}
	secret := driftSecretLines(t)
	for _, line := range driftLines(out) {
		if !slices.Contains(secret, line) && (!strings.HasPrefix(line, resource+": ") || !strings.HasSuffix(line, "observed absent"+driftHiddenMarker)) {
			t.Errorf("line %q is not %s reported absent", line, resource)
		}
	}
}

// driftPeopleEaterAnswering answers the people-eater objects the flags render as the
// render writes them, the changed one absent or relabeled, and every other read
// through answer, since driftAnswering knows no people-eater object (gt-8j8584).
func driftPeopleEaterAnswering(t *testing.T, answer update.RunFunc, flags clusterRenderFlags, changed string, absent bool) update.RunFunc {
	t.Helper()
	_, docs, err := peopleEaterDocuments(flags)
	if err != nil {
		t.Fatalf("building the people-eater objects: %v", err)
	}
	objects := map[string]any{}
	for _, doc := range docs {
		objects[strings.ToLower(doc.Kind)+"/"+doc.Name] = doc.Value
	}
	return func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		if len(args) < 2 || objects[args[1]] == nil {
			return answer(ctx, dir, env, name, args...)
		}
		switch {
		case args[1] != changed:
			return driftLiveAnswer(t, objects[args[1]], nil), 0, nil
		case absent:
			return "", 0, nil
		}
		relabel := func(_ *testing.T, live map[string]any) {
			driftObjectAt(live, "metadata", "labels")["app.kubernetes.io/managed-by"] = "someone-else"
		}
		if strings.HasPrefix(changed, "networkpolicy/") {
			// A NetworkPolicy carries no labels; its pod selector is what changes.
			relabel = func(_ *testing.T, live map[string]any) {
				driftObjectAt(live, "spec", "podSelector", "matchLabels")["app.kubernetes.io/name"] = "someone-else"
			}
		}
		return driftLiveAnswer(t, objects[args[1]], relabel), 0, nil
	}
}

// TestTownClusterDriftComparesThePeopleEaterService: a recorded people-eater image
// compares its Deployment, its NetworkPolicies and its funnel CronJob, and a difference
// or an absence exits 1 (gt-8j8584, gt-f9cloj).
func TestTownClusterDriftComparesThePeopleEaterService(t *testing.T) {
	t.Parallel()
	image := "registry.example.test/people-eater@sha256:" + strings.Repeat("5", 64)
	deployment, cronJob := "deployment/"+k8speopleeater.Name, "cronjob/"+k8speopleeater.FunnelName
	policy := "networkpolicy/" + k8speopleeater.Name
	rows := []struct {
		name, resource string
		absent         bool
		want           int
	}{
		{name: "a cluster in step", want: 0},
		{name: "a differing Deployment", resource: deployment, want: 1},
		{name: "an absent Deployment", resource: deployment, absent: true, want: 1},
		{name: "a differing funnel CronJob", resource: cronJob, want: 1},
		{name: "a differing NetworkPolicy", resource: policy, want: 1},
		{name: "an absent NetworkPolicy", resource: policy, absent: true, want: 1},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, out, town := driftTestSeams(t, func(f *clusterRenderFlags) { f.peopleEaterImage = image })
			flags := driftTestFlags(t, town)
			d.kubectl = driftPeopleEaterAnswering(t, driftAnswering(t, driftTestRendered(t, d, flags), nil), flags, tc.resource, tc.absent)
			err := runClusterDrift(context.Background(), d)
			if got := driftExit(err); got != tc.want || (tc.resource != "" && !strings.Contains(out.String(), tc.resource+": ")) {
				t.Fatalf("exit = %d (err: %v), want %d naming %s; printed:\n%s", got, err, tc.want, tc.resource, out.String())
			}
			if n := strings.Count(out.String(), "NetworkPolicy/"); n != 0 {
				t.Errorf("printed %d NetworkPolicy not-compared lines, want none when the grant reads them:\n%s", n, out.String())
			}
		})
	}
}

// TestTownClusterDriftNamesAForbiddenPeopleEaterPolicyAsNotCompared: a read the cluster
// refuses as Forbidden names its policy as not compared and is no difference, and any
// other failed read is an unreadable input (gt-f9cloj).
func TestTownClusterDriftNamesAForbiddenPeopleEaterPolicyAsNotCompared(t *testing.T) {
	t.Parallel()
	image := "registry.example.test/people-eater@sha256:" + strings.Repeat("5", 64)
	policy := "networkpolicy/" + k8speopleeater.Name
	line := "NetworkPolicy/" + k8speopleeater.Name + ": not compared: the read grant is not applied; run gt town cluster plan and apply (docs/guides/cluster-deploy.md, Plan)"
	rows := []struct {
		name, output string
		want         int
		named        bool
	}{
		{"a Forbidden read", `Error from server (Forbidden): networkpolicies.networking.k8s.io "people-eater" is forbidden`, 0, true},
		{"another failed read", `Error from server (InternalError): networkpolicies.networking.k8s.io "people-eater" is unavailable`, driftExitUnreadable, false},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, out, town := driftTestSeams(t, func(f *clusterRenderFlags) { f.peopleEaterImage = image })
			flags := driftTestFlags(t, town)
			answer := driftPeopleEaterAnswering(t, driftAnswering(t, driftTestRendered(t, d, flags), nil), flags, "", false)
			d.kubectl = func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
				if len(args) > 1 && args[1] == policy {
					return tc.output, 1, nil
				}
				return answer(ctx, dir, env, name, args...)
			}
			err := runClusterDrift(context.Background(), d)
			if got := driftExit(err); got != tc.want {
				t.Fatalf("exit = %d (err: %v), want %d; printed:\n%s", got, err, tc.want, out.String())
			}
			if got := strings.Contains(out.String(), line+"\n"); got != tc.named {
				t.Errorf("printed the not-compared line %v, want %v:\n%s", got, tc.named, out.String())
			}
		})
	}
}

// TestTownClusterDriftReadsNoPolicyWithoutAPeopleEaterImage: with no people-eater image
// recorded, the compare reads no NetworkPolicy (gt-f9cloj).
func TestTownClusterDriftReadsNoPolicyWithoutAPeopleEaterImage(t *testing.T) {
	t.Parallel()
	d, _, town := driftTestSeams(t, nil)
	var calls []string
	d.kubectl = driftRecordReads(driftAnswering(t, driftTestRendered(t, d, driftTestFlags(t, town)), nil), &calls)
	if err := runClusterDrift(context.Background(), d); err != nil {
		t.Fatalf("comparing with no people-eater image: %v", err)
	}
	if slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "networkpolicy/") }) {
		t.Errorf("read a NetworkPolicy with no people-eater image recorded: %q", calls)
	}
}

// TestTownClusterDriftRefusesAPeopleEaterImageThatIsNotADigest: an invalid config ends the run before any read (gt-8j8584).
func TestTownClusterDriftRefusesAPeopleEaterImageThatIsNotADigest(t *testing.T) {
	t.Parallel()
	d, _, _ := driftTestSeams(t, func(f *clusterRenderFlags) { f.peopleEaterImage = "registry.example.test/people-eater:latest" })
	d.kubectl = driftNoRead(t)
	err := runClusterDrift(context.Background(), d)
	if got := driftExit(err); got != driftExitUnreadable || !strings.Contains(err.Error(), "Config.Image") {
		t.Fatalf("exit = %d (err: %v), want %d naming Config.Image", got, err, driftExitUnreadable)
	}
}

// The gate runner's live objects a cluster in step holds: the control render with
// the fields the API server fills in, the dind cpu limit 12 of
// values.control.yaml, and config.yml at the capacity 2 the control values name.
// They are not derived from the render at test time, so a change to a template
// constant or the values makes the compare report the difference instead of the
// fixture following the render; when the change is wanted on the cluster too,
// regenerate them from the control render through driftLiveAnswer's server fields.
const (
	driftRunnerDeploymentFixture = "forgejo_runner_deployment.live.json"
	driftRunnerConfigFixture     = "forgejo_runner_config.live.json"
)

// driftRecordedValue returns the object a recorded fixture compares: the object
// a captured document holds under its _capture header. A document with no
// header is refused, naming the file and saying a recorded object is captured
// with `gt town cluster capture`, never written by hand; so is a header that
// does not name the cluster, the instant and the uid, or a captured document
// that holds no object, so the failure shows which fixture is broken.
func driftRecordedValue(name string, document map[string]any) (map[string]any, error) {
	raw, captured := document["_capture"]
	if !captured {
		return nil, fmt.Errorf("%s: the recorded object has no _capture header; a recorded object is captured with gt town cluster capture, never written by hand", name)
	}
	header, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: the _capture header is not an object", name)
	}
	for _, field := range []string{"cluster", "at", "uid"} {
		value, ok := header[field].(string)
		if !ok || value == "" {
			return nil, fmt.Errorf("%s: the _capture header's %s is missing or empty", name, field)
		}
	}
	object, ok := document["object"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: the captured document holds no object", name)
	}
	return object, nil
}

// driftRecordedObject reads a recorded live object, the JSON kubectl answered
// with, from testdata; a captured fixture's _capture header is unwrapped to the
// object it holds.
func driftRecordedObject(t *testing.T, name string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("reading the recorded %s: %v", name, err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatalf("decoding the recorded %s: %v", name, err)
	}
	object, err := driftRecordedValue(name, document)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return object
}

// TestDriftRecordedValue covers the unwrap a captured fixture needs: a document
// with the _capture header returns the object it holds, a document with no
// header is refused naming the file and the capture command, and a broken
// capture fails naming the file.
func TestDriftRecordedValue(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, file, body, want, wantErr string
	}{
		{name: "a captured document returns its inner object", file: "wrapped.json", body: `{"_capture":{"cluster":"gt-sbx","at":"2026-11-25T18:00:00Z","uid":"u-1"},"object":{"kind":"ConfigMap","metadata":{"uid":"u-1"}}}`, want: `{"kind":"ConfigMap","metadata":{"uid":"u-1"}}`},
		{name: "a document with no capture header is refused", file: "bare.json", body: `{"kind":"ConfigMap","metadata":{"uid":"u-2"}}`, wantErr: "gt town cluster capture"},
		{name: "an empty cluster is refused", file: "cluster.json", body: `{"_capture":{"cluster":"","at":"2026-11-25T18:00:00Z","uid":"u-1"},"object":{"metadata":{"uid":"u-1"}}}`, wantErr: "cluster"},
		{name: "an empty at is refused", file: "at.json", body: `{"_capture":{"cluster":"gt-sbx","at":"","uid":"u-1"},"object":{"metadata":{"uid":"u-1"}}}`, wantErr: "at"},
		{name: "an empty uid is refused", file: "uid.json", body: `{"_capture":{"cluster":"gt-sbx","at":"2026-11-25T18:00:00Z","uid":""},"object":{"metadata":{"uid":"u-1"}}}`, wantErr: "uid"},
		{name: "a _capture header that is not an object is refused", file: "header.json", body: `{"_capture":"captured","object":{"metadata":{"uid":"u-1"}}}`, wantErr: "not an object"},
		{name: "a captured document with no object is refused", file: "object.json", body: `{"_capture":{"cluster":"gt-sbx","at":"2026-11-25T18:00:00Z","uid":"u-1"}}`, wantErr: "holds no object"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var document map[string]any
			if err := json.Unmarshal([]byte(tc.body), &document); err != nil {
				t.Fatalf("decoding %s: %v", tc.file, err)
			}
			object, err := driftRecordedValue(tc.file, document)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.file) || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("%s: object, err = %v, %v; want an error naming the file and %q", tc.file, object, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("%s: %v", tc.file, err)
			}
			got, err := json.Marshal(object)
			if err != nil {
				t.Fatalf("encoding the object of %s: %v", tc.file, err)
			}
			if string(got) != tc.want {
				t.Errorf("%s: object = %s, want %s", tc.file, got, tc.want)
			}
		})
	}
}

// driftRecordedAnswer answers the named resources with a recorded live object
// exactly as it was recorded, and every other read with answer.
func driftRecordedAnswer(t *testing.T, answer update.RunFunc, recorded map[string]map[string]any) update.RunFunc {
	t.Helper()
	return func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		if len(args) > 1 {
			if object, ok := recorded[args[1]]; ok {
				encoded, err := json.Marshal(object)
				if err != nil {
					t.Fatalf("encoding the recorded %s answer: %v", args[1], err)
				}
				return string(encoded), 0, nil
			}
		}
		return answer(ctx, dir, env, name, args...)
	}
}

// driftControlRunner is the control cluster's values, held to the dind CPU the case
// names on the limit, the request and the quota, so a test renders a runner that
// differs from the record.
func driftControlRunner(t *testing.T, dindCPU string) forgejorunner.Values {
	t.Helper()
	v, err := testControlValues()
	if err != nil {
		t.Fatalf("reading the control cluster's values: %v", err)
	}
	if dindCPU != "" {
		v.DindResources.CPU = dindCPU
		v.DindRequests.CPU = dindCPU
		v.CPUQuota = dindCPU
	}
	return v
}

// testRunnerDriftTargets is the command's runner seam rendering the test
// control values, so the compare names the labels the checked-in records hold.
func testRunnerDriftTargets() ([]driftTarget, error) {
	return bothRunnersDriftTargets(testControlValues, forgejorunner.AuxValues, forgejorunner.Build)
}

// driftRunnerRendering is the command's runner seam rendering v.
func driftRunnerRendering(t *testing.T, v forgejorunner.Values) func() ([]driftTarget, error) {
	t.Helper()
	m, err := forgejorunner.Build(v)
	if err != nil {
		t.Fatalf("rendering the runner: %v", err)
	}
	targets := runnerDriftTargets(m)
	return func() ([]driftTarget, error) { return targets, nil }
}

// TestTownClusterDriftHoldsARunnerInStep holds the control render to the
// recorded live objects of a cluster in step: no difference on either object and
// exit 0. The runner's live answer is the checked-in record, never an object the
// test renders, so the case cannot pass by serving the runner render back to
// itself.
func TestTownClusterDriftHoldsARunnerInStep(t *testing.T) {
	t.Parallel()
	d, out, town := driftTestSeams(t, nil)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	d.kubectl = driftRecordedAnswer(t, driftAnswering(t, m, nil), driftRunnerRecorded(t))
	err := runClusterDrift(context.Background(), d)
	if got := driftExit(err); got != 0 {
		t.Fatalf("exit = %d, want 0 (err: %v); printed:\n%s", got, err, out.String())
	}
	if got, want := driftLines(out), driftSecretLines(t); !slices.Equal(got, want) {
		t.Errorf("printed %q for a cluster in step, want only the not-compared Secret lines %q", got, want)
	}
}

// TestTownClusterDriftReportsTheGateRunnersDindShareAndItsQuota holds the recorded
// cluster's dind request of 4 and limit of 16 to a render of 6 for both, which is one
// line for the cpu request and one for the limit, and the changed line of
// config.yml, whose quota the render holds at 6, as a '-' and a '+' line.
func TestTownClusterDriftReportsTheGateRunnersDindShareAndItsQuota(t *testing.T) {
	t.Parallel()
	recorded := driftRunnerRecorded(t)
	six := driftControlRunner(t, "6")
	built := mustBuildRunner(t, six)
	deploymentLine := "deployment/" + forgejorunner.Name + ": "
	configLine := "configmap/" + forgejorunner.Name + "-config: "
	d, out, town := driftTestSeams(t, nil)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	d.runner = driftRunnerRendering(t, six)
	d.kubectl = driftRecordedAnswer(t, driftAnswering(t, m, nil), recorded)
	err := runClusterDrift(context.Background(), d)
	if got := driftExit(err); got != 1 {
		t.Fatalf("exit = %d, want 1 (err: %v); printed:\n%s", got, err, out.String())
	}
	live := driftTemplateMeta(recorded["deployment/"+forgejorunner.Name])["annotations"].(map[string]any)
	wantLines := []string{
		deploymentLine + driftWantDifference(t, "spec.template.metadata.annotations.gt.dev/config-digest",
			built.Deployment.Spec.Template.Metadata.Annotations["gt.dev/config-digest"], live["gt.dev/config-digest"]),
		deploymentLine + driftWantDifference(t, "spec.template.spec.initContainers[name=dind].resources.limits.cpu", "6", "16"),
		deploymentLine + driftWantDifference(t, "spec.template.spec.initContainers[name=dind].resources.requests.cpu", "6", "4"),
		configLine + "data.config.yml:",
		configLine + "-     CI_CPU_QUOTA: '8'",
		configLine + "+     CI_CPU_QUOTA: '6'",
	}
	wantLines = append(wantLines, driftSecretLines(t)...)
	if got := driftLines(out); !slices.Equal(got, wantLines) {
		t.Errorf("printed\n%q\nwant\n%q", got, wantLines)
	}
}

// driftRunnerRecorded is the recorded live answer for the runner's Deployment and
// ConfigMap, the two objects a compare reads.
func driftRunnerRecorded(t *testing.T) map[string]map[string]any {
	t.Helper()
	return map[string]map[string]any{
		"deployment/" + forgejorunner.Name:            driftRecordedObject(t, driftRunnerDeploymentFixture),
		"configmap/" + forgejorunner.Name + "-config": driftRecordedObject(t, driftRunnerConfigFixture),
	}
}

// TestTownClusterDriftReportsEachRunnerDifference moves one field of the
// recorded live Deployment in the render, so the compare must name the grace
// period, the strategy and an argument by path.
func TestTownClusterDriftReportsEachRunnerDifference(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		moved    func(t *testing.T, rendered map[string]any)
		path     string
		rendered any
		// observed is the recorded live value at the path, read from the record
		// rather than a template constant, so the case does not couple to one.
		observed func(t *testing.T, live map[string]any) any
	}{
		{
			name: "a grace period",
			moved: func(_ *testing.T, rendered map[string]any) {
				driftPodSpec(rendered)["terminationGracePeriodSeconds"] = 60
			},
			path:     "spec.template.spec.terminationGracePeriodSeconds",
			rendered: 60,
			observed: func(_ *testing.T, live map[string]any) any {
				return driftPodSpec(live)["terminationGracePeriodSeconds"]
			},
		},
		{
			name: "a strategy",
			moved: func(_ *testing.T, rendered map[string]any) {
				driftObjectAt(rendered, "spec", "strategy")["type"] = "RollingUpdate"
			},
			path:     "spec.strategy.type",
			rendered: "RollingUpdate",
			observed: func(_ *testing.T, live map[string]any) any {
				return driftObjectAt(live, "spec", "strategy")["type"]
			},
		},
		{
			name: "an argument",
			moved: func(t *testing.T, rendered map[string]any) {
				driftInitContainer(t, rendered, "dind")["args"] = []any{"--insecure-registry=forgejo:3999"}
			},
			path:     "spec.template.spec.initContainers[name=dind].args[0]",
			rendered: "--insecure-registry=forgejo:3999",
			observed: func(t *testing.T, live map[string]any) any {
				return driftInitContainer(t, live, "dind")["args"].([]any)[0]
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, out, town := driftTestSeams(t, nil)
			m := driftTestRendered(t, d, driftTestFlags(t, town))
			live := driftRecordedObject(t, driftRunnerDeploymentFixture)
			rendered := driftRecordedObject(t, driftRunnerDeploymentFixture)
			tc.moved(t, rendered)
			targets := runnerDriftTargets(mustBuildRunner(t, driftControlRunner(t, "")))
			for i := range targets {
				if targets[i].kind == "Deployment" {
					targets[i].object = rendered
				}
			}
			d.runner = func() ([]driftTarget, error) { return targets, nil }
			d.kubectl = driftRecordedAnswer(t, driftAnswering(t, m, nil), map[string]map[string]any{
				"deployment/" + forgejorunner.Name: live,
			})
			err := runClusterDrift(context.Background(), d)
			if got := driftExit(err); got != 1 {
				t.Fatalf("exit = %d, want 1 (err: %v); printed:\n%s", got, err, out.String())
			}
			wantLines := []string{"deployment/" + forgejorunner.Name + ": " + driftWantDifference(t, tc.path, tc.rendered, tc.observed(t, live))}
			wantLines = append(wantLines, driftSecretLines(t)...)
			if got := driftLines(out); !slices.Equal(got, wantLines) {
				t.Errorf("printed\n%q\nwant\n%q", got, wantLines)
			}
		})
	}
}

// TestTownClusterDriftReportsAnAuxRunnerDifference holds the live aux Deployment's
// replicas to two against the render's one, so the compare names
// deployment/forgejo-runner-aux and the second runner cannot drift unseen
// (gt-xdutdk).
func TestTownClusterDriftReportsAnAuxRunnerDifference(t *testing.T) {
	t.Parallel()
	d, out, town := driftTestSeams(t, nil)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	auxValues, err := forgejorunner.AuxValues()
	if err != nil {
		t.Fatalf("reading the aux runner's values: %v", err)
	}
	aux := mustBuildRunner(t, auxValues)
	resource := "deployment/" + auxValues.Name
	answer := driftAnswering(t, m, nil)
	d.kubectl = func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		if len(args) > 1 && args[1] == resource {
			return driftLiveAnswer(t, aux.Deployment, func(_ *testing.T, live map[string]any) { driftObjectAt(live, "spec")["replicas"] = 2 }), 0, nil
		}
		return answer(ctx, dir, env, name, args...)
	}
	if err := runClusterDrift(context.Background(), d); driftExit(err) != 1 {
		t.Fatalf("exit = %d, want 1 (err: %v); printed:\n%s", driftExit(err), err, out.String())
	}
	want := append([]string{resource + ": " + driftWantDifference(t, "spec.replicas", 1, 2)}, driftSecretLines(t)...)
	if got := driftLines(out); !slices.Equal(got, want) {
		t.Errorf("printed\n%q\nwant\n%q", got, want)
	}
}

// mustBuildRunner renders v's runner manifests, failing the test when they
// cannot be built.
func mustBuildRunner(t *testing.T, v forgejorunner.Values) forgejorunner.Manifests {
	t.Helper()
	m, err := forgejorunner.Build(v)
	if err != nil {
		t.Fatalf("rendering the runner: %v", err)
	}
	return m
}

// TestTownClusterDriftReportsTheRunnersConfig holds a recorded ConfigMap whose
// config.yml differs on one line to the header naming data.config.yml and the
// changed line as a '-' and a '+' line, and no other line of the document.
func TestTownClusterDriftReportsTheRunnersConfig(t *testing.T) {
	t.Parallel()
	d, out, town := driftTestSeams(t, nil)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	live := driftRecordedObject(t, driftRunnerConfigFixture)
	recordedConfig := live["data"].(map[string]any)["config.yml"].(string)
	liveConfig := strings.Replace(recordedConfig, "capacity: 2", "capacity: 1", 1)
	if liveConfig == recordedConfig {
		t.Fatal("fixture: the recorded config.yml names no capacity of 2")
	}
	live["data"].(map[string]any)["config.yml"] = liveConfig
	d.kubectl = driftRecordedAnswer(t, driftAnswering(t, m, nil), map[string]map[string]any{
		"configmap/" + forgejorunner.Name + "-config": live,
	})
	err := runClusterDrift(context.Background(), d)
	if got := driftExit(err); got != 1 {
		t.Fatalf("exit = %d, want 1 (err: %v); printed:\n%s", got, err, out.String())
	}
	wantLines := []string{
		"configmap/" + forgejorunner.Name + "-config: data.config.yml:",
		"configmap/" + forgejorunner.Name + "-config: -   capacity: 1",
		"configmap/" + forgejorunner.Name + "-config: +   capacity: 2",
	}
	wantLines = append(wantLines, driftSecretLines(t)...)
	if got := driftLines(out); !slices.Equal(got, wantLines) {
		t.Errorf("printed\n%q\nwant\n%q", got, wantLines)
	}
}

// TestTownClusterDriftRefusesAnUnreadableGateRunner holds the runner Deployment
// and ConfigMap the cluster does not hold to the unreadable exit status, never 0
// or 1.
func TestTownClusterDriftRefusesAnUnreadableGateRunner(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		resource string
	}{
		{name: "the runner is absent", resource: "deployment/" + forgejorunner.Name},
		{name: "the runner's config is absent", resource: "configmap/" + forgejorunner.Name + "-config"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, out, town := driftTestSeams(t, nil)
			answer := driftAnswering(t, driftTestRendered(t, d, driftTestFlags(t, town)), nil)
			d.kubectl = func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
				if len(args) > 1 && args[1] == tc.resource {
					// kubectl's status for an object the cluster does not hold.
					return "", 1, nil
				}
				return answer(ctx, dir, env, name, args...)
			}
			err := runClusterDrift(context.Background(), d)
			if got := driftExit(err); got != driftExitUnreadable {
				t.Fatalf("exit = %d, want %d (err: %v); printed:\n%s", got, driftExitUnreadable, err, out.String())
			}
			if want := "the live " + tc.resource + " could not be read"; !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not hold %q", err, want)
			}
			if got := driftLines(out); got != nil {
				t.Errorf("printed %q beside the refusal, want nothing", got)
			}
		})
	}
}

// TestTownClusterDriftRefusesARunnerItCannotRender holds the control runner's
// values file refusing to the unreadable exit status, before any cluster read.
func TestTownClusterDriftRefusesARunnerItCannotRender(t *testing.T) {
	t.Parallel()
	d, out, _ := driftTestSeams(t, nil)
	d.runner = func() ([]driftTarget, error) {
		return bothRunnersDriftTargets(
			func() (forgejorunner.Values, error) {
				return forgejorunner.Values{}, errors.New("values.control.yaml: capacity: want a job count of zero or more")
			},
			forgejorunner.AuxValues, forgejorunner.Build,
		)
	}
	d.kubectl = driftNoRead(t)
	err := runClusterDrift(context.Background(), d)
	if got := driftExit(err); got != driftExitUnreadable {
		t.Fatalf("exit = %d, want %d (err: %v); printed:\n%s", got, driftExitUnreadable, err, out.String())
	}
	if want := "reading the control cluster's runner values"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not hold %q", err, want)
	}
	if got := driftLines(out); got != nil {
		t.Errorf("printed %q beside the refusal, want nothing", got)
	}
}

// TestTownClusterDriftRefusesAnAuxRunnerItCannotRender holds an aux values file
// that cannot be decoded and an aux build that refuses to the unreadable exit
// status through both runners' render, naming the aux runner (gt-xdutdk).
func TestTownClusterDriftRefusesAnAuxRunnerItCannotRender(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		values func() (forgejorunner.Values, error)
		build  func(forgejorunner.Values) (forgejorunner.Manifests, error)
		want   string
	}{
		{
			name: "the aux values cannot be read",
			values: func() (forgejorunner.Values, error) {
				return forgejorunner.Values{}, errors.New("values.aux.yaml: capacity: want a job count of zero or more")
			},
			build: forgejorunner.Build,
			want:  "reading the aux runner's values",
		},
		{
			name:   "the aux render refuses",
			values: forgejorunner.AuxValues,
			build: func(v forgejorunner.Values) (forgejorunner.Manifests, error) {
				if v.Name != "" { // only the aux values name a runner
					return forgejorunner.Manifests{}, errors.New("the dind share is empty")
				}
				return forgejorunner.Build(v)
			},
			want: "rendering the aux runner",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, out, _ := driftTestSeams(t, nil)
			d.runner = func() ([]driftTarget, error) {
				return bothRunnersDriftTargets(forgejorunner.ControlValues, tc.values, tc.build)
			}
			d.kubectl = driftNoRead(t)
			err := runClusterDrift(context.Background(), d)
			if got := driftExit(err); got != driftExitUnreadable {
				t.Fatalf("exit = %d, want %d (err: %v); printed:\n%s", got, driftExitUnreadable, err, out.String())
			}
			if !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "cannot render the runners to compare") || driftLines(out) != nil {
				t.Errorf("error %q, printed %q: want an error holding %q and the neutral runner wrap, and no line", err, driftLines(out), tc.want)
			}
		})
	}
}

// TestTownClusterDriftRefusesADepsWithoutTheRunnerRender holds a deps value that
// never got its runner seam to the unreadable exit status: a run that cannot
// render the runners is never a cluster in step, and it does not panic.
func TestTownClusterDriftRefusesADepsWithoutTheRunnerRender(t *testing.T) {
	t.Parallel()
	d, out, _ := driftTestSeams(t, nil)
	d.runner = nil
	d.kubectl = driftNoRead(t)
	err := runClusterDrift(context.Background(), d)
	if got := driftExit(err); got != driftExitUnreadable {
		t.Fatalf("exit = %d, want %d (err: %v); printed:\n%s", got, driftExitUnreadable, err, out.String())
	}
	if want := "no render of the runners is wired"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not hold %q", err, want)
	}
}

// TestRunnerDriftTargetsRefusesAValueOrBuildItCannotRead holds the runner's
// targets to both refusals: values that cannot be decoded and a build that
// refuses are errors, never a target list the compare reads as a cluster in
// step.
func TestRunnerDriftTargetsRefusesAValueOrBuildItCannotRead(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		values func() (forgejorunner.Values, error)
		build  func(forgejorunner.Values) (forgejorunner.Manifests, error)
		want   string
	}{
		{
			name: "the values cannot be read",
			values: func() (forgejorunner.Values, error) {
				return forgejorunner.Values{}, errors.New("values.control.yaml: capacity: want a job count of zero or more")
			},
			build: forgejorunner.Build,
			want:  "reading the control cluster's runner values",
		},
		{
			name:   "the render refuses",
			values: forgejorunner.ControlValues,
			build: func(forgejorunner.Values) (forgejorunner.Manifests, error) {
				return forgejorunner.Manifests{}, errors.New("the dind share is empty")
			},
			want: "rendering the runner",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			targets, err := runnerDriftTargetsFrom(tc.values, tc.build)
			if err == nil {
				t.Fatalf("targets = %d with no error, want the refusal", len(targets))
			}
			if targets != nil {
				t.Errorf("targets = %v beside the error, want none", targets)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not hold %q", err, tc.want)
			}
		})
	}
}

// driftPolicyReads is every hand-applied object the compare reads after the
// render's objects, in the order policyDriftTargets lists them. It is derived
// from that one list, so a test never repeats the objects the compare covers
// (gt-aar839).
func driftPolicyReads(t *testing.T) []string {
	t.Helper()
	targets, err := policyDriftTargets()
	if err != nil {
		t.Fatalf("reading the embedded admission and RBAC documents: %v", err)
	}
	reads := make([]string, 0, len(targets))
	for _, target := range targets {
		reads = append(reads, target.resource)
	}
	return reads
}

// driftStatic holds the embedded static set, read once and cloned to each caller.
var driftStatic planRenderedCache[[]k8s.StaticObject]

// driftStaticSet is the embedded static set the compare reads, cloned per caller so no test sees another's change.
func driftStaticSet(t *testing.T) []k8s.StaticObject {
	t.Helper()
	return driftStatic.get(t, func() []k8s.StaticObject {
		objects, err := k8s.Static()
		if err != nil {
			t.Fatalf("reading the embedded static set: %v", err)
		}
		return objects
	}, cloneStaticObjects)
}

// cloneStaticObjects copies the slice and each object's document, so a caller cannot change the cached set.
func cloneStaticObjects(objects []k8s.StaticObject) []k8s.StaticObject {
	out := slices.Clone(objects)
	for i := range out {
		out[i].Doc = slices.Clone(out[i].Doc)
	}
	return out
}

// TestTownClusterDriftStaticSetCopiesItsSlice: a caller that changes its objects does not change the cached set.
func TestTownClusterDriftStaticSetCopiesItsSlice(t *testing.T) {
	t.Parallel()
	first := driftStaticSet(t)
	want := first[0].Doc[0]
	if want == 'z' {
		t.Fatal("the static set's first document starts with 'z', so this test cannot see a change")
	}
	first[0].Doc[0] = 'z'
	if got := driftStaticSet(t)[0].Doc[0]; got != want {
		t.Errorf("the next call read the first caller's document change %q, want %q", got, want)
	}
}

// driftStaticReads is every static object the compare reads after the
// hand-applied policy rows, in the order staticObjectTargets lists them, derived
// from that one list (gt-w6g6ok).
func driftStaticReads(t *testing.T) []string {
	t.Helper()
	targets, _, err := staticObjectTargets(driftStaticSet(t), policyTargetsCovered)
	if err != nil {
		t.Fatalf("building the static objects' targets: %v", err)
	}
	reads := make([]string, 0, len(targets))
	for _, target := range targets {
		reads = append(reads, target.resource)
	}
	return reads
}

// driftSecretLines is the not-compared line each static Secret prints, derived
// from the same walk the compare uses (gt-w6g6ok).
func driftSecretLines(t *testing.T) []string {
	t.Helper()
	_, notCompared, err := staticObjectTargets(driftStaticSet(t), policyTargetsCovered)
	if err != nil {
		t.Fatalf("building the static objects' targets: %v", err)
	}
	if len(notCompared) == 0 {
		t.Fatal("the embedded static set holds no Secret, so this fixture is stale")
	}
	return notCompared
}

// driftReadPlurals maps a drift read's kind, before the slash, to its granted resource.
var driftReadPlurals = map[string]string{
	"deployment":                       "deployments",
	"configmap":                        "configmaps",
	"service":                          "services",
	"persistentvolumeclaim":            "persistentvolumeclaims",
	"serviceaccount":                   "serviceaccounts",
	"cronjob":                          "cronjobs",
	"networkpolicy":                    "networkpolicies",
	"validatingadmissionpolicy":        "validatingadmissionpolicies",
	"validatingadmissionpolicybinding": "validatingadmissionpolicybindings",
	"clusterrole":                      "clusterroles",
	"clusterrolebinding":               "clusterrolebindings",
	"priorityclass":                    "priorityclasses",
	"namespace":                        "namespaces",
	"role":                             "roles",
	"rolebinding":                      "rolebindings",
}

// TestTownClusterDriftReadsMatchTheGolden derives the compare's reads from the
// run itself and holds the set to the golden the ClusterRole is checked against.
// The seams render every namespaced object, so a kind the compare gains or drops
// shows here whichever flag renders it.
func TestTownClusterDriftReadsMatchTheGolden(t *testing.T) {
	t.Parallel()
	// The people-eater image is recorded too, so the compare reads its NetworkPolicies (gt-f9cloj).
	d, _, town := driftControlObjectSeams(t, func(f *clusterRenderFlags) {
		f.trackerBackup = true
		f.trackerBackupImage = "registry.example.test/postgres@sha256:" + strings.Repeat("4", 64)
		f.peopleEaterImage = "registry.example.test/people-eater@sha256:" + strings.Repeat("5", 64)
	})
	flags := driftTestFlags(t, town)
	var calls []string
	d.kubectl = driftRecordReads(driftPeopleEaterAnswering(t, driftAnswering(t, driftTestRendered(t, d, flags), nil), flags, "", false), &calls)
	if err := compareClusterDrift(context.Background(), d); err != nil {
		t.Fatalf("comparing the render with its live form: %v", err)
	}
	read := map[string]bool{}
	for _, call := range calls {
		plural, known := driftReadPlurals[strings.SplitN(call, "/", 2)[0]]
		if !known {
			t.Fatalf("the compare reads %q, which driftReadPlurals does not map; add the kind and a golden line", call)
		}
		read[plural] = true
	}
	raw, err := os.ReadFile(filepath.FromSlash("testdata/drift-reads.golden"))
	if err != nil {
		t.Fatalf("reading the golden: %v", err)
	}
	golden := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if fields := strings.Fields(line); len(fields) == 2 {
			golden[fields[1]] = true
		} else {
			t.Fatalf("golden line %q is not `<verb> <resource>`", line)
		}
	}
	if got, want := slices.Sorted(maps.Keys(read)), slices.Sorted(maps.Keys(golden)); !slices.Equal(got, want) {
		t.Errorf("the compare reads %q, and the golden lists %q", got, want)
	}
}
