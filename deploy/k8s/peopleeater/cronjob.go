package peopleeater

import (
	"strconv"

	"github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// FunnelName names the funnel CronJob and its funnel container; DraftName names
// the draft container beside it; FunnelSchedule runs the job Mondays at 06:00 in
// the controller manager's time zone, which a CronJob with no timeZone takes.
const (
	FunnelName      = "people-eater-funnel"
	DraftName       = "people-eater-draft"
	FunnelSchedule  = "0 6 * * 1"
	FunnelTokenFile = "funnel-token" //nolint:gosec // a Secret key name, not a credential
	ProfileFile     = "profile"
)

// FunnelLabels label the funnel CronJob and its pods; they name the funnel, not the service.
func FunnelLabels() map[string]string {
	return map[string]string{"app.kubernetes.io/name": FunnelName, "app.kubernetes.io/managed-by": "gt"}
}

// FunnelCronJob renders the weekly funnel run. Forbid and the deadline stop overlapping and hung runs; the pod runs as Identity and mounts what the serve pod mounts. The draft command runs in a second regular container, not an init container, so a failed draft does not stop the funnel.
func FunnelCronJob(c Config) daemon.CronJob {
	automount, allowEscalation, readOnlyRoot := false, false, true
	mode, runAs := int32(0o440), Identity
	funnel := daemon.Container{
		Name: FunnelName, Image: c.Image,
		Args:            []string{"funnel", "-service=http://" + Name + ":" + strconv.Itoa(Port), "-token-file=" + SecretDir + "/" + FunnelTokenFile, "-profile=" + SecretDir + "/" + ProfileFile, "-candidates-dir=" + DataDir + "/exec/candidates", "-scores-dir=" + DataDir + "/exec/scores", "-seen-file=" + DataDir + "/exec/hn-seen.jsonl"},
		Env:             []daemon.EnvVar{{Name: "HOME", Value: "/tmp"}},
		Resources:       &daemon.ContainerResources{Requests: map[string]string{"cpu": "50m", "memory": "128Mi"}, Limits: map[string]string{"memory": "512Mi"}},
		SecurityContext: &daemon.ContainerSecurityContext{AllowPrivilegeEscalation: &allowEscalation, ReadOnlyRootFilesystem: &readOnlyRoot, Capabilities: &daemon.Capabilities{Drop: []string{"ALL"}}},
		VolumeMounts:    []daemon.VolumeMount{{Name: secretVolume, MountPath: SecretDir, ReadOnly: true}, {Name: dataVolume, MountPath: DataDir}, {Name: tmpVolume, MountPath: "/tmp"}},
	}
	draft := funnel
	draft.Name = DraftName
	draft.Args = []string{"draft", "-service=http://" + Name + ":" + strconv.Itoa(Port), "-token-file=" + SecretDir + "/" + FunnelTokenFile, "-profile=" + SecretDir + "/" + ProfileFile, "-voice-dir=" + DataDir + "/exec/inputs/voice", "-sources=" + DataDir + "/exec/inputs/sources.json", "-deny-file=" + DataDir + "/exec/inputs/deny.txt", "-out-dir=" + DataDir + "/exec/drafts", "-cards-dir=" + DataDir + "/exec/cards", "-n=2"}
	return daemon.CronJob{
		TypeMeta: daemon.TypeMeta{APIVersion: "batch/v1", Kind: "CronJob"},
		Metadata: daemon.ObjectMeta{Name: FunnelName, Namespace: c.Namespace, Labels: FunnelLabels()},
		Spec: daemon.CronJobSpec{
			Schedule: FunnelSchedule, ConcurrencyPolicy: "Forbid", SuccessfulJobsHistoryLimit: 1, FailedJobsHistoryLimit: 3,
			JobTemplate: daemon.JobTemplate{Spec: daemon.JobSpec{
				BackoffLimit: 0, ActiveDeadlineSeconds: 1800,
				Template: daemon.PodTemplate{Metadata: daemon.PodTemplateMeta{Labels: FunnelLabels()}, Spec: daemon.PodSpec{
					AutomountServiceAccountToken: &automount, RestartPolicy: "Never",
					SecurityContext: &daemon.PodSecurityContext{RunAsUser: &runAs, RunAsGroup: &runAs, FSGroup: &runAs},
					Containers:      []daemon.Container{funnel, draft},
					Volumes: []daemon.Volume{
						// Whole Secret: no items and no optional, so a missing funnel-token or profile key stops the pod or the funnel exits non-zero (pe-6uy); never a silent skip.
						{Name: secretVolume, Secret: &daemon.SecretVolumeSource{SecretName: c.SecretName, DefaultMode: &mode}},
						// Shared with the serve pod on one ReadWriteOnce claim. That holds only while the control cluster is one k3s server in the colima VM gt-control (one node per colima list); a second node needs the funnel to have its own claim.
						{Name: dataVolume, PersistentVolumeClaim: &daemon.PVCVolumeSource{ClaimName: c.ClaimName}},
						{Name: tmpVolume, EmptyDir: &daemon.EmptyDirVolumeSource{}},
					},
				}},
			}},
		},
	}
}
