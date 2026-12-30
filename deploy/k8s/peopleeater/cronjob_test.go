package peopleeater

import (
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// TestFunnelCronJob holds the funnel CronJob's schedule, Job, pod, arguments, mounts and volumes to the spec.
func TestFunnelCronJob(t *testing.T) {
	t.Parallel()
	c := testConfig()
	j := FunnelCronJob(c)
	job := j.Spec.JobTemplate.Spec
	pod := job.Template.Spec
	if len(pod.Containers) != 2 {
		t.Fatalf("FunnelCronJob(%+v) has %d containers, want 2", c, len(pod.Containers))
	}
	ct, draft := pod.Containers[0], pod.Containers[1]
	wantLabels := map[string]string{"app.kubernetes.io/name": "people-eater-funnel", "app.kubernetes.io/managed-by": "gt"}
	// The mounts and volumes render in the order secret, data, tmp; a short list panics and fails the test.
	sm, dm, tm := ct.VolumeMounts[0], ct.VolumeMounts[1], ct.VolumeMounts[2]
	sv, dv, tv := pod.Volumes[0], pod.Volumes[1], pod.Volumes[2]
	sc, cs := pod.SecurityContext, ct.SecurityContext
	rows := map[string]bool{
		"metadata and job":               j.APIVersion == "batch/v1" && j.Kind == "CronJob" && j.Metadata.Name == FunnelName && j.Metadata.Namespace == c.Namespace && maps.Equal(j.Metadata.Labels, wantLabels) && maps.Equal(job.Template.Metadata.Labels, wantLabels) && !maps.Equal(wantLabels, labels()) && j.Spec.Schedule == "0 6 * * 1" && j.Spec.ConcurrencyPolicy == "Forbid" && j.Spec.SuccessfulJobsHistoryLimit == 1 && j.Spec.FailedJobsHistoryLimit == 3 && job.BackoffLimit == 0 && job.ActiveDeadlineSeconds == 1800 && pod.RestartPolicy == "Never" && pod.AutomountServiceAccountToken != nil && !*pod.AutomountServiceAccountToken && sc != nil && sc.RunAsUser != nil && *sc.RunAsUser == Identity && sc.RunAsGroup != nil && *sc.RunAsGroup == Identity && sc.FSGroup != nil && *sc.FSGroup == Identity,
		"args":                           ct.Name == FunnelName && ct.Image == c.Image && imageRefRE.MatchString(ct.Image) && slices.Equal(ct.Args, []string{"funnel", "-service=http://people-eater:8080", "-token-file=/var/run/secrets/people-eater/funnel-token", "-profile=/var/run/secrets/people-eater/profile", "-candidates-dir=/var/lib/people-eater/exec/candidates", "-scores-dir=/var/lib/people-eater/exec/scores", "-seen-file=/var/lib/people-eater/exec/hn-seen.jsonl"}) && !slices.ContainsFunc(ct.Args, tokenShaped) && slices.Equal(ct.Env, []daemon.EnvVar{{Name: "HOME", Value: "/tmp"}}),
		"resources, security and mounts": ct.Resources != nil && maps.Equal(ct.Resources.Requests, map[string]string{"cpu": "50m", "memory": "128Mi"}) && maps.Equal(ct.Resources.Limits, map[string]string{"memory": "512Mi"}) && cs != nil && cs.AllowPrivilegeEscalation != nil && !*cs.AllowPrivilegeEscalation && cs.ReadOnlyRootFilesystem != nil && *cs.ReadOnlyRootFilesystem && cs.Capabilities != nil && slices.Equal(cs.Capabilities.Drop, []string{"ALL"}) && sm.Name == secretVolume && sm.MountPath == SecretDir && sm.ReadOnly && sv.Name == secretVolume && sv.Secret != nil && sv.Secret.SecretName == c.SecretName && len(sv.Secret.Items) == 0 && dm.Name == dataVolume && dm.MountPath == DataDir && !dm.ReadOnly && dv.Name == dataVolume && dv.PersistentVolumeClaim != nil && dv.PersistentVolumeClaim.ClaimName == c.ClaimName && tm.Name == tmpVolume && tm.MountPath == "/tmp" && !tm.ReadOnly && tv.Name == tmpVolume && tv.EmptyDir != nil,
		"draft name and args":            draft.Name == "people-eater-draft" && slices.Equal(draft.Args, []string{"draft", "-service=http://people-eater:8080", "-token-file=/var/run/secrets/people-eater/funnel-token", "-profile=/var/run/secrets/people-eater/profile", "-voice-dir=/var/lib/people-eater/exec/inputs/voice", "-sources=/var/lib/people-eater/exec/inputs/sources.json", "-deny-file=/var/lib/people-eater/exec/inputs/deny.txt", "-out-dir=/var/lib/people-eater/exec/drafts", "-cards-dir=/var/lib/people-eater/exec/cards", "-n=2"}) && !slices.ContainsFunc(draft.Args, tokenShaped),
		"draft image, env, resources, security and mounts": draft.Image == ct.Image && draft.Image == c.Image && reflect.DeepEqual(draft.Env, ct.Env) && reflect.DeepEqual(draft.Resources, ct.Resources) && reflect.DeepEqual(draft.SecurityContext, ct.SecurityContext) && slices.Equal(draft.VolumeMounts, ct.VolumeMounts) && len(pod.InitContainers) == 0,
	}
	for name, ok := range rows {
		if !ok {
			t.Errorf("%s: FunnelCronJob(%+v) = %+v", name, c, j)
		}
	}
}
