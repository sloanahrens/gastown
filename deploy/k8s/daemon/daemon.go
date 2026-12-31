// Package daemon renders the Kubernetes objects the town's daemon needs on the
// control cluster: the namespace, the ServiceAccount the pod runs as, the
// claims that carry the town root, the landing work root and the host's Dolt
// backups, the Service that keeps the name forgejo, one Secret per file of the
// daemon's secrets manifest, the Deployment itself, the seed helper Pod
// BuildHelper returns, the bindings that give the pod the sweep roles
// deploy/k8s/sweep-rbac.yaml defines, and the Role that lets a deployer read the
// render's own Secrets by name. It renders only, so no apply path and no
// Kubernetes client lives here.
//
// The pod mounts each volume at the path the compose container mounts it at, so
// no setting that names a path changes at the move. Mounts holds
// that table, and the town-state claim's entries are internal/manifestdata's
// daemon-owned rows, so the volume seed and this package cannot disagree.
//
// The local-path provisioner does not enforce a claim's size, so a claim grows
// past its request with nothing to stop it. A claim on that class therefore
// carries gt/size-enforced: "false"; a class whose provisioner enforces the
// size carries no annotation.
//
// The Deployment runs one replica under Recreate, because two daemons must
// never hold the town's volume at once, and its pod template runs as the
// ServiceAccount daemon. The container's arguments are the live compose file's
// daemon command (liveDaemonCommand, internal/templates/daemon_compose.go). Its
// environment starts from the map the compose writer renders (ComposeSpec.Env),
// with every name decided for a pod by podEnvDecisions: the pod sets its
// container-mode pair, its stable owner name and its clock, keeps the Dolt
// endpoint and the provider settings, and drops the engine, the Mac's
// kubeconfig and the takeover switch. It also sets FORGEJO_API_URL from
// Values.ForgeHost, TRACKER_URL from Values.Tracker, and the cloud directory
// names from the host paths Values mounts.
// TestPodEnvDecisions holds a decision for every live name,
// TestPodEnvEqualsTheComposeEnv holds the two services equal but for the names
// composeOnlyEnv lists, and TestPodCommandEqualsTheComposeCommand holds the
// arguments. The container carries no preStop hook:
// SIGTERM plus terminationGracePeriodSeconds is the drain, which is DrainBound:
// the landing-step drain, the heartbeat grace and the Dolt stop, named once in
// manifestdata.
//
// Values.Image is the digest reference read from deploy/values/images.yaml,
// which `gt update images` writes; the render refuses a tag, so
// the pod runs the commit the values file records. The live Deployment carries
// gt/town-owner: pod and is not rendered without ConfirmContainerStopped: the
// Docker Desktop container owns the town until it is stopped, and only one of
// the two may own it.
//
// Values.Rehearsal renders a smaller pod that may run beside the live container:
// it names its own namespace (never DefaultNamespace, the sweep's, the cache
// trim's or the Forgejo namespace), carries gt/town-owner: rehearsal, needs no
// ConfirmContainerStopped, mounts only the rehearsalSecrets entries and no
// landing work root, mounts the dolt-backup claim read-only, and binds no sweep
// or cache-trim role.
//
// Values.HostGatewayIP fills the live pod's hostAliases for DoltHostName, since a
// pod has no Docker Desktop's name for the host; the operator reads the address
// from the control VM. Empty, or a rehearsal, the pod carries no alias and the
// Deployment opens with a comment saying so. A rehearsal runs beside
// the live container and must not reach the live Dolt server.
//
// Values.ProxyImage gives a live pod the two socat relays the compose override
// runs beside the daemon, so the sandbox sling works from a pod as it does from
// the container; a rehearsal never renders either. The field's
// comment holds the contract.
//
// Values.PolecatImage puts the polecat image's digest on the pod template and in
// a read-only file beside the daemon's, so one Deployment change moves both halves
// of the pair. The field's comment holds the contract.
//
// Values.Tracker renders trackerd beside the daemon and the dashboard: on
// loopback, with the DSN Secret's key in TRACKER_DSN, and published on TrackerPort
// by a socat sidecar. Values.TrackerBackup adds the tracker's nightly
// dump beside it: a CronJob whose pod runs trackerbackup in TrackerBackupImage and
// writes the dumps to the tracker-backup claim.
//
// The bindings name the Roles and ClusterRole of deploy/k8s/sweep-rbac.yaml and
// copy no rule from it: the daemon's own kubectl calls and the sweep Job read
// through the same grants, and a manifest that renames one fails the coverage
// test rather than the first live sweep.
//
// Values.IncludeStatic writes the six static control-cluster manifests that
// deploy/k8s/static.go embeds, right after the ServiceAccount: the
// cluster-scoped objects first, so the admission policies exist before the
// Services they judge, then the namespaced ones. A namespaced object outside the
// render's namespace, the sweep's or Forgejo's is refused, judged by the
// document's bytes rather than the fields beside them.
//
// The goldens under testdata are regenerated by
// `go test ./deploy/k8s/daemon -update`. That run compares each golden with the
// renderer's output, rewrites it, and fails, so a rewrite is reviewed before a
// run without -update passes again.
package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/deploy/k8s"
	"github.com/steveyegge/gastown/internal/manifestdata"
)

const (
	// Name labels every object as the daemon's and names the Deployment.
	Name = "daemon"
	// ServiceAccountName is the service account the pod runs as.
	ServiceAccountName = "daemon"
	// DefaultNamespace is the namespace every object lands in when Values
	// names none.
	DefaultNamespace = "gt"
	// TownOwnerAnnotation marks the Deployment that owns the town, and
	// TownOwnerPod is its value. The compose container and the pod may never
	// own the town at once.
	TownOwnerAnnotation = "gt/town-owner"
	TownOwnerPod        = "pod"
	// TownOwnerRehearsal is the owner of a rehearsal Deployment, which runs
	// beside the live container and never owns the town.
	TownOwnerRehearsal = "rehearsal"
	// RehearsalFlag is the --rehearsal flag the image's entrypoint registers; daemonArgs appends it last.
	RehearsalFlag = "--rehearsal"
	// OMTokenFile and ForgeTokenFile are the deploy/daemon/secrets.yaml entries
	// whose Secrets the pod mounts at the paths the entrypoint's arguments name
	// (manifestdata.LiveOMTokenPath and manifestdata.LiveForgeTokenPath).
	OMTokenFile    = "om-daemon-token" //nolint:gosec // a file name, not a credential
	ForgeTokenFile = "forgejo-landing.env"
	// RehearsalForgeTokenFile is the read-only forge token a rehearsal mounts at
	// the path ForgeTokenFile would take: the landing bot's token never reaches a
	// rehearsal pod.
	RehearsalForgeTokenFile = "forgejo-viewer.env" //nolint:gosec // a file name, not a credential
	// OMTokenMetaFile is the om token's expiry sidecar (daemon.om_token_meta).
	OMTokenMetaFile = "om-daemon-token.meta" //nolint:gosec // a file name, not a credential
	// CloudCheckKeySecretName is the operator's Secret holding the cloud
	// check's GCP service-account key, and CloudCheckKeyKey is its one data
	// key. The Secret is created outside this render; the render mounts it at
	// CloudCheckKeyPath only when Values.CloudCheckKey says the operator has
	// the key file.
	CloudCheckKeySecretName = "gt-cloud-check-gcp" //nolint:gosec // a Secret name, not a credential
	CloudCheckKeyKey        = "key.json"
	CloudCheckKeyPath       = "/var/run/secrets/gt-cloud-check/key.json"
	// CloudCheckKeyFile is the name of the operator's config-directory file the
	// Secret is created from, and the annotation the create line reads.
	CloudCheckKeyFile = CloudCheckKeySecretName
	// DeepSeekBalanceSecretName is the operator's Secret holding the DeepSeek
	// balance patrol's key file, DeepSeekBalanceKey its one data key, and
	// DeepSeekBalancePath where the pod mounts it, which is the patrol's default
	// key file (config.DeepSeekBalanceDefaultKeyFile). The Secret is created
	// outside the render from the operator's config-directory file
	// DeepSeekBalanceFile, and mounted only when Values.DeepSeekBalanceKey says
	// the operator has that file, so a town without it runs the patrol
	// unconfigured rather than waiting on a Secret that was never created.
	// The key's content never enters a manifest.
	DeepSeekBalanceSecretName = "gt-deepseek-balance" //nolint:gosec // a Secret name, not a credential
	DeepSeekBalanceKey        = "deepseek.env"
	DeepSeekBalancePath       = "/var/run/secrets/gt-deepseek-balance/deepseek.env"
	// DeepSeekBalanceFile is the operator's config-directory file the Secret is
	// created from, and the annotation the create line reads.
	DeepSeekBalanceFile = DeepSeekBalanceKey
	// SMTPSecretName is the operator's Secret holding the SMTP password file, at
	// SMTPSecretPath (config.DefaultSMTPPassFile) with SMTPSecretKey its one data
	// key. The Secret is created from SMTPSecretFile outside the render; the
	// password never enters a manifest.
	SMTPSecretName = "gt-smtp"                           //nolint:gosec // G101: a Secret name, not a credential.
	SMTPSecretKey  = "smtp.env"                          //nolint:gosec // G101: a data key name, not a credential.
	SMTPSecretPath = "/var/run/secrets/gt-smtp/smtp.env" //nolint:gosec // G101: a Secret mount path, not a credential.
	SMTPSecretFile = SMTPSecretKey                       //nolint:gosec // G101: a config-directory file name, not a credential.
	// HMConfigSecretName is the operator's Secret holding the derived hm config:
	// the file `gt daemon compose write` derives under the town's .runtime, with
	// the database, the embedder and the reranker at the host. hm reads its config
	// as one JSON file named by HM_CONFIG, so the render mounts the Secret's key at
	// HMConfigPath and sets HM_CONFIG to it, only when Values.HMConfig says the
	// derived file exists. HMConfigSource is that file's path under the
	// town root, the annotation the create line reads; a test pins it to the path
	// the compose write derives.
	HMConfigSecretName = "gt-hm-config" //nolint:gosec // a Secret name, not a credential
	HMConfigKey        = "hm-config.json"
	HMConfigPath       = "/var/run/secrets/gt-hm/hm-config.json"
	HMConfigSource     = ".runtime/container/hm-config.json"
	// The sweep's roles in deploy/k8s/sweep-rbac.yaml. The render binds the
	// pod's service account to them and copies no rule from them.
	SweepNamespace     = "gt-sweeps"
	SweepRole          = "sweep-runner"
	SweepReaderRole    = "gt-sweep-reader"
	CacheTrimNamespace = "forgejo"
	CacheTrimRole      = "gt-ci-cache-trim"
	// SecretNamesRole is the Role in the render's namespace that lets a deployer
	// read the render's own Secrets by name, and DeployerGroup is the group its
	// binding grants it to. The rule names the Secrets the render writes or mounts,
	// because RBAC cannot grant existence without data: the deployer's Secret
	// preflight gets each name, and get returns the Secret object, values included,
	// so the group can read the values of those Secrets. list or watch would read
	// every Secret in the namespace, so the rule carries get alone.
	SecretNamesRole = "deployer-secret-names"
	DeployerGroup   = "gt-deployers"
	// terminationGraceMargin keeps the pod alive past the drain, so the kubelet's
	// SIGKILL lands after the daemon has finished stopping.
	terminationGraceMargin = 30 * time.Second
	// DrainBound is the longest the daemon's SIGTERM drain can take to stop: the
	// landing-step drain, the heartbeat grace and the Dolt stop, summed in
	// manifestdata (shutdown.go). The pod's grace is sized from the same sum.
	DrainBound = manifestdata.ShutdownDrainSum
	// MinimumTerminationGraceSeconds is the shortest grace period the render
	// accepts: DrainBound plus terminationGraceMargin, in whole seconds. A shorter
	// grace SIGKILLs the pod while its drain still runs.
	MinimumTerminationGraceSeconds = int((DrainBound + terminationGraceMargin) / time.Second)
	// DefaultTerminationGraceSeconds is the grace period when Values names none:
	// the minimum, so the drain and its margin finish before the kubelet's SIGKILL.
	DefaultTerminationGraceSeconds = MinimumTerminationGraceSeconds
	// TownStateClaim is the claim carrying the daemon-owned town root, and the
	// pod volume name it is mounted by.
	TownStateClaim = "town-state"
	// LandingWorkClaim is the claim carrying the landing worker's work root,
	// and the pod volume name it is mounted by.
	LandingWorkClaim = "landing-work"
	// DoltBackupClaim is the claim carrying the host's Dolt backups, and the pod
	// volume name it is mounted by. It is a claim of its own so a backup never
	// fills the town-state volume, and the off-box copy is made from the pod.
	DoltBackupClaim = "dolt-backup"
	// TownStateBackupVolume is the pod volume that carries the host's town-state
	// backups: a hostPath at the directory Values.TownStateBackupHostPath names.
	// The live pod mounts it read-write and a rehearsal read-only, so a
	// rehearsal can read the archives it restores but never write them. It has
	// no claim, since the archives are the host's, not the volume seed's.
	TownStateBackupVolume = "town-state-backup"
	// CloudReportsVolume and CloudReleasesVolume carry the host's cloud ledger directories.
	CloudReportsVolume  = "cloud-reports"
	CloudReleasesVolume = "cloud-releases"
	// TempVolume is the pod's scratch volume: an emptyDir at TempPath carrying
	// GOTMPDIR and TMPDIR.
	TempVolume = "gotmp"
	// ForgejoName is the name of the Service that keeps the daemon reaching
	// Forgejo as forgejo:3000, which the rig remotes, the pins file and the
	// registry names embed.
	ForgejoName = "forgejo"
	// ForgejoPort is the port the Service publishes.
	ForgejoPort = 3000
	// DefaultTownStateStorage is the town-state claim's size when Values names
	// none.
	DefaultTownStateStorage = "20Gi"
	// DefaultLandingWorkStorage is the landing-work claim's size when Values
	// names none.
	DefaultLandingWorkStorage = "20Gi"
	// DefaultDoltBackupStorage is the dolt-backup claim's size when Values names
	// none.
	DefaultDoltBackupStorage = "20Gi"
	// DefaultStorageClass is the claims' storage class when Values names none.
	DefaultStorageClass = "local-path"
	// DefaultForgejoService and DefaultForgejoNamespace name the Forgejo
	// Service in the control cluster the daemon's Service resolves to. A caller
	// that leaves both Values fields empty takes this pair.
	DefaultForgejoService   = "forgejo"
	DefaultForgejoNamespace = "forgejo"
	// SecretNamePrefix starts each rendered Secret's name, so every Secret this
	// package renders is recognizable beside the operator's.
	SecretNamePrefix = "daemon-"
	// SourceFileAnnotation names the config-directory file a Secret is filled
	// from.
	SourceFileAnnotation = "gt/source-file"
	// SizeEnforcedAnnotation marks a claim whose provisioner does not enforce
	// the requested size.
	SizeEnforcedAnnotation = "gt/size-enforced"
	// sizeNotEnforced is SizeEnforcedAnnotation's value on DefaultStorageClass.
	sizeNotEnforced = "false"
)

// The paths the pod mounts the daemon's volumes at, identical to the paths the
// compose container mounts them at, so the settings' landing work root
// (patrols.landing_worker.work_root) and the agent env blocks' GOTMPDIR and
// TMPDIR need no change at the move.
const (
	TownRootPath    = manifestdata.PodTownRoot
	LandingWorkPath = manifestdata.PodLandingWorkPath
	TempPath        = "/Users/Shared/gt-gotmp.noindex"
)

// The polecat image's digest travels on the pod template as an annotation, and a
// read-only downward-API file carries it into the pod at PolecatImagePath, so one
// change to the Deployment moves the daemon image and the polecat image together.
// The file is mounted by subPath, so the pod reads the value it
// started with; a new value is a new template, which is a rollout.
const (
	PolecatImageAnnotation = "gastown.dev/polecat-image"
	PolecatImageVolume     = "polecat-image"
	PolecatImageFile       = "polecat-image"
	PolecatImagePath       = "/run/gt/image/" + PolecatImageFile
)

// The dashboard is a second Deployment on the town-state claim, reached through a
// loopback port-forward. Its pod carries its own labels, so the
// daemon's selector never matches it.
const (
	DashboardName      = "dashboard"
	DashboardPort      = 8787
	DashboardTmpVolume = "dashboard-tmp"
	DashboardTmpPath   = "/tmp"
	// ViewerTokenFile is the read-only Forgejo token the dashboard page reads from
	// $XDG_CONFIG_HOME/gt, the same Secret entry a rehearsal mounts.
	ViewerTokenFile = RehearsalForgeTokenFile
	// dashboardViewerPath is where the dashboard container mounts the viewer token:
	// the file the page reads, which the daemon container's Secrets loop also
	// mounts at this path.
	dashboardViewerPath = manifestdata.LiveConfigDirPath + "/" + ViewerTokenFile
)

// The tracker is a third Deployment beside the daemon and the dashboard.
// trackerd refuses any non-loopback -listen
// (tracker/server/server.go, RequireLoopback), so the pod runs it on loopback and
// a socat sidecar publishes it on TrackerPort. The two ports differ on purpose: a
// wildcard 7433 listener cannot bind beside a loopback 7433 one.
const (
	// TrackerName names the trackerd Deployment and labels its pod.
	TrackerName = "trackerd"
	// TrackerPort is where the relay listens and where another pod reaches
	// trackerd; trackerService publishes it.
	TrackerPort = 7433
	// TrackerListenPort is trackerd's loopback port, the relay's target.
	TrackerListenPort = 7434
	// TrackerRelayContainer names the socat sidecar that publishes TrackerListenPort
	// on TrackerPort.
	TrackerRelayContainer = "tracker-relay"
	// TrackerDSNEnv and TrackerDSNKey name trackerd's connection string: the
	// environment variable, and the key of Values.TrackerDSNSecret it reads.
	TrackerDSNEnv = "TRACKER_DSN"
	TrackerDSNKey = "dsn"
	// TrackerURLEnv is the variable the daemon container carries when
	// Values.Tracker is set: the tracker Service's URL, so every process the pod
	// starts (the daemon and the wrapped gt and bd) reaches the tracker without
	// a per-process file.
	TrackerURLEnv = "TRACKER_URL"
	// daemonTrackerDir holds the daemon's 0600 token copy, read-only; daemonTrackerPath
	// is the file TRACKER_TOKEN_FILE names.
	daemonTrackerDir               = "/run/daemon/tracker" //nolint:gosec // a directory path, not a credential
	daemonTrackerPath              = daemonTrackerDir + "/" + BdGatewayTokenKey
	daemonTrackerTokenSecretVolume = "daemon-tracker-token-secret" //nolint:gosec // a volume name, not a credential
	daemonTrackerTokenVolume       = "daemon-tracker-token"        //nolint:gosec // a volume name, not a credential
	daemonTrackerTokenInit         = "daemon-tracker-token-copy"
)

// trackerd's own share, small and separate from the daemon's Values.CPU and
// Values.Memory. The daemon's figures are sized for the town's whole
// workload, and a tracker pod that asks for them leaves the control node too
// little room for a tier-sweep Job. trackerd serves HTTP over a Postgres pool
// capped at 30 connections (tracker/cmd/trackerd/pool.go, defaultPoolMaxConns),
// so its footprint is a Go runtime plus those connections: 250m and 256Mi carry
// the service at rest, and 1 CPU and 1Gi bound a burst of queries with headroom
// above the request. The request stays below the limit because a query burst is
// short and the tracker has no measured share to reserve.
const (
	trackerCPURequest    = "250m"
	trackerMemoryRequest = "256Mi"
	trackerCPULimit      = "1"
	trackerMemoryLimit   = "1Gi"
)

// trackerResourceRequests is trackerd's requested share; each call builds its own
// map, so requests and limits never share one.
func trackerResourceRequests() map[string]string {
	return map[string]string{"cpu": trackerCPURequest, "memory": trackerMemoryRequest}
}

// trackerResourceLimits is trackerd's share at its ceiling.
func trackerResourceLimits() map[string]string {
	return map[string]string{"cpu": trackerCPULimit, "memory": trackerMemoryLimit}
}

// The tracker's nightly dump is a CronJob beside the tracker. Its pod
// has an init container that copies trackerbackup out of the daemon image into an
// emptyDir, and a main container from the postgres image, whose pg_dump is the one
// the caller's image names. The dumps land on TrackerBackupClaim, or on the host
// directory Values.TrackerBackupHostPath names.
const (
	// TrackerBackupName names the CronJob and labels its pods.
	TrackerBackupName = "tracker-backup"
	// TrackerBackupClaim is the claim the dumps land on, and the volume name the
	// main container mounts the dump directory by.
	TrackerBackupClaim = "tracker-backup"
	// TrackerBackupPath is where the main container mounts the dump directory:
	// the -dir trackerbackup writes its dumps to.
	TrackerBackupPath = "/backups"
	// TrackerBackupBinVolume is the emptyDir the init container fills and the main
	// container reads, mounted at TrackerBackupBinPath.
	TrackerBackupBinVolume = "trackerbackup-bin"
	TrackerBackupBinPath   = "/opt/trackerbackup"
	// trackerBackupSource is the binary's path in the daemon image, and
	// trackerBackupBinary its path in the emptyDir.
	trackerBackupSource = "/usr/local/bin/trackerbackup"
	trackerBackupBinary = TrackerBackupBinPath + "/trackerbackup"
	// TrackerBackupCopyContainer and TrackerBackupDumpContainer name the init
	// container that copies the binary and the main container that runs it.
	TrackerBackupCopyContainer = "trackerbackup-copy"
	TrackerBackupDumpContainer = "trackerbackup"
	// TrackerBackupKeep is how many dumps trackerbackup keeps, tonight's included.
	TrackerBackupKeep = 14
	// TrackerBackupPgBin is the postgres image's pg_dump directory. The image's
	// major version is the caller's TrackerBackupImage, which must match the 17.x
	// server in deploy/tracker/docker-compose.yml.
	TrackerBackupPgBin = "/usr/lib/postgresql/17/bin"
	// DefaultTrackerBackupStorage is the dump claim's size when Values names none.
	DefaultTrackerBackupStorage = "5Gi"
	// DefaultTrackerBackupSchedule runs the dump daily at 03:30 in the controller
	// manager's time zone, which a CronJob with no timeZone takes.
	DefaultTrackerBackupSchedule = "30 3 * * *"
	// trackerBackupConcurrency forbids a run while the last one is still going: a
	// second run's stale-partial sweep would delete the partial the first writes.
	trackerBackupConcurrency = "Forbid"
	// trackerBackupSuccessfulHistory and trackerBackupFailedHistory are the finished
	// Jobs the cluster keeps.
	trackerBackupSuccessfulHistory = 1
	trackerBackupFailedHistory     = 3
	// trackerBackupBackoffLimit is how many times a failed pod is retried, and
	// trackerBackupDeadlineSeconds bounds one run, so a hung pg_dump ends.
	trackerBackupBackoffLimit    = 1
	trackerBackupDeadlineSeconds = 1800
)

var (
	dns1123LabelRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	// storageRE is the whole grammar this builder accepts: a non-zero whole
	// number and one of the four binary suffixes. It is narrower than
	// Kubernetes' own quantity grammar on purpose, and the error names what it
	// accepts.
	storageRE = regexp.MustCompile(`^[1-9][0-9]*(Ki|Mi|Gi|Ti)$`)
	// imageRefRE is the values file's daemon reference: a repository ending in
	// @sha256:<64 lowercase hex>. A tag does not match, so a pod cannot run a
	// commit the values file does not name.
	imageRefRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._:/-]*@sha256:[0-9a-f]{64}$`)
	// cpuRE is the container's CPU share: whole cores or millicores.
	cpuRE = regexp.MustCompile(`^[1-9][0-9]*m?$`)
	// forgeHostRE is the bare host:port the entrypoint accepts. It is the shape
	// of config.ForgeHostPattern, whose port range check follows the match; the
	// import rule keeps internal/config out of the renderer, and the parity test
	// holds the two.
	forgeHostRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*:([0-9]{1,5})$`)
	// envNameRE is an environment variable name, the shape os.Getenv reads.
	envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// envRefRE matches a ${VAR} reference, which is a name and not a literal
	// value, so an environment value carrying one is not a secret.
	envRefRE = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*\}`)
)

// The environment the render sets itself. Values.Env may not name either: the
// pod reads the town root and the config directory the render mounts, and a
// caller's value would shadow them.
const (
	TownRootEnv   = "GT_TOWN_ROOT"
	ConfigHomeEnv = "XDG_CONFIG_HOME"
)

// The pod's container-mode names. internal/config declares these names and the
// value; the import rule keeps internal/config out of the renderer, and
// TestPodEnvConstantsMatchConfig holds the copies equal. `gt daemon
// container-entrypoint` refuses to start anything unless GT_DAEMON_SUPERVISOR
// is SupervisorContainer (internal/cmd/daemon_container_entrypoint.go,
// runContainerEntrypoint), and daemon.DetectSelf refuses container mode with no
// GT_DAEMON_CONTAINER_NAME, never guessing an owner id (internal/daemon/
// daemon.go, DetectSelf). GT_DAEMON_TAKEOVER stays compose-only: the pod's
// rollout is the Deployment's.
const (
	ContainerModeEnv = "GT_DAEMON_SUPERVISOR"
	ContainerNameEnv = "GT_DAEMON_CONTAINER_NAME"
	TakeoverEnv      = "GT_DAEMON_TAKEOVER"
	// SupervisorContainer is internal/config.SupervisorContainer: the value
	// GT_DAEMON_SUPERVISOR carries to put `gt daemon run` in container mode.
	SupervisorContainer = "container"
)

// The other environment names the pod decides, restated here because the
// renderer imports no settings package.
const (
	timeZoneEnv            = "TZ"
	kubeconfigEnv          = "KUBECONFIG"
	hmConfigEnv            = "HM_CONFIG"
	dockerHostEnv          = "DOCKER_HOST"
	doltServerHostEnv      = "BEADS_DOLT_SERVER_HOST"
	doltServerPortEnv      = "BEADS_DOLT_SERVER_PORT"
	doltPoolReadTimeoutEnv = "BEADS_DOLT_POOL_READ_TIMEOUT"
	doltBackupRootEnv      = "GT_DOLT_BACKUP_ROOT"
	cloudReportsEnv        = "GT_CLOUD_REPORTS_DIR"
	cloudReleasesEnv       = "GT_CLOUD_RELEASES_DIR"
	cloudOffEnv            = "GT_OFF_DIR"
	awsRegionEnv           = "AWS_REGION"
	// forgejoAPIURLEnv is the Forgejo API root the forge-reading children read.
	// The render sets it from Values.ForgeHost, not from the decision table: the
	// compose file carries no such name, so validateEnv refuses a caller's entry
	// for it the way it refuses a name the pod sets.
	forgejoAPIURLEnv = "FORGEJO_API_URL"
	// storypointsEmbedURLEnv is the Ollama endpoint the weekly story-points retrain
	// embeds with (internal/metrics/storypoints_train.go). The render sets it from
	// StorypointsEmbedURL, so validateEnv refuses a caller's entry for it as a name
	// the pod sets itself.
	storypointsEmbedURLEnv = "STORYPOINTS_EMBED_URL"
)

const (
	// PodTimeZone is the zone the pod's TZ carries, the live container's
	// polecat_pool.timezone: the daemon's 04:30 maintenance window reads local
	// time, so a pod in UTC would move it by hours.
	PodTimeZone = "America/Chicago"
	// DoltHostName is the name the pod reaches the host's Dolt server by, the
	// name the settings' BEADS_DOLT_SERVER_HOST carries. The live pod's
	// hostAliases maps it to the host gateway, so the pod keeps the compose value.
	DoltHostName = "host.docker.internal"
	// StorypointsEmbedURL is where the pod's weekly story-points retrain embeds: the
	// host's Ollama, at the name the pod reaches the host by. The retrain's own
	// default is its process loopback, which in the pod is the pod itself, so the
	// render names the host instead.
	StorypointsEmbedURL = "http://" + DoltHostName + ":11434"
	// RegistryProxyContainer and GatewayProxyContainer name the two socat
	// sidecars that stand in for the compose override's relays, and
	// RegistryProxyPort and GatewayProxyPort are the ports the sandbox sling
	// reaches them at: a pod without them can land a branch but cannot sling a
	// polecat.
	RegistryProxyContainer = "registry-proxy"
	GatewayProxyContainer  = "gateway-proxy"
	RegistryProxyPort      = 5001
	GatewayProxyPort       = 28443
	// proxyMemory is every relay's memory share; proxyCPU is the tracker-relay
	// sidecar's share, which stays 10m because that relay is in another pod and
	// nobody has read its throttle counters. The daemon pod's two relays take
	// Values.GatewayProxyCPU and Values.RegistryProxyCPU, defaulting to the two
	// constants below: this 10m throttled the gateway relay in 86 percent of
	// periods while it used 21.4 core-seconds, and the figures are a
	// first size, since throttled use shows average demand only, not the burst.
	// Requests equal limits, so each relay's share is promised, not burst.
	proxyCPU    = "10m"
	proxyMemory = "64Mi"
	// defaultGatewayProxyCPU and defaultRegistryProxyCPU are the daemon pod's two
	// relay CPU shares when their Values field is empty.
	defaultGatewayProxyCPU  = "250m"
	defaultRegistryProxyCPU = "100m"
	// DoltBackupPath is where the compose file mounts the host's Dolt backups.
	// The pod mounts the same path: the dolt-backup claim, or the host directory
	// DoltBackupHostPath names. GT_DOLT_BACKUP_ROOT names it in the live pod.
	DoltBackupPath = manifestdata.PodDoltBackupPath
	// OMConfigSubPath is the om config's path inside the town-state volume, which
	// the pod mounts at manifestdata.LiveOMConfigPath. It is no Secret: the config
	// carries no credential, and the row it sits in is private.
	OMConfigSubPath = ".runtime/container/om-config.json"
	// ClaudeBeadsRoot is the host's ~/.claude/.beads, which the compose daemon binds
	// read-write. The pod mounts nothing there (TestClaudeBeadsDirIsMountedOrDropped),
	// and the Deployment's head comment names the root (noClaudeBeadsComment).
	ClaudeBeadsRoot = manifestdata.PodClaudeBeadsRoot
	// noHostAliasComment is the Deployment's head comment when the pod carries no
	// gateway alias, so a reader of the manifest knows the Dolt name does not
	// resolve in this pod rather than assuming it does.
	noHostAliasComment = "no hostAliases: this pod has no gateway alias, so " + DoltHostName + " does not resolve in it"
	// noClaudeBeadsComment is the Deployment's head comment for the claude beads
	// root the pod does not mount, and the one place the drop's reason is written:
	// the host's copy is outside the town root and no claim carries one. The
	// reaper's missing-root tolerance that keeps the drop safe is pinned by
	// TestWispReaperSkipsMissingExtraRoot.
	noClaudeBeadsComment = "no " + ClaudeBeadsRoot + " mount: the host's claude beads database is outside the town root and no claim carries a copy, so this pod has none; the wisp reaper skips its missing root (TestWispReaperSkipsMissingExtraRoot)"
)

// noProxyComment is the Deployment's head comment when Values.ProxyImage is
// empty: the live compose file's two relays have no sidecar in this pod, so the
// sandbox sling's two local names have no listener rather than a working one.
var noProxyComment = fmt.Sprintf(
	"no proxy sidecars: Values.ProxyImage is empty, so 127.0.0.1:%d and 127.0.0.1:%d have no listener in this pod",
	RegistryProxyPort, GatewayProxyPort,
)

// podEnvDecision is the pod's answer for one environment name: keep the
// container's value, set a value of the pod's own, or carry nothing and name
// why. Exactly one field is set; TestPodEnvDecisions holds that.
type podEnvDecision struct {
	// keep carries Values.Env's value unchanged.
	keep bool
	// value is the value the pod sets itself, whatever Values.Env holds. The
	// render refuses a caller's entry for such a name, so a different value is
	// never silently dropped.
	value string
	// drop is why the pod carries no such name; the name and the reason are in
	// composeOnlyEnv.
	drop string
}

// podEnvDecisions decides every name the live compose daemon service or the
// town's daemon.env carries. The pod reaches the same Dolt and
// keeps the same clock as the container it replaces; it drops what only the
// Docker Desktop container can use. A Values.Env name absent here is refused by
// validateEnv rather than carried undecided.
var podEnvDecisions = map[string]podEnvDecision{
	// The pod's identity: both names are required to start and to record an
	// owner, and the container name is the Deployment's so it survives a
	// restart under Recreate with one replica.
	ContainerModeEnv: {value: SupervisorContainer},
	ContainerNameEnv: {value: Name},
	// The engine, the Mac's kubeconfig, the derived hm config, the host
	// wrapper's cloud directories and the takeover switch describe the
	// container on the Mac, not a pod; of these the pod sets hm and cloud
	// itself only when the Values mount what they point at.
	dockerHostEnv:    {drop: "the pod has no Docker engine; the tier sweep runs as a gt-sweeps Job (gt-cd5rqa)"},
	TakeoverEnv:      {drop: "the pod's rollout is the Deployment's, and a standing takeover would pass an owner the pod's probe cannot ask an engine about (gt-wgr6ck)"},
	kubeconfigEnv:    {drop: "the files are written on the Mac under the town root and point at Mac-side API addresses; the pod uses its service account"},
	hmConfigEnv:      {drop: "the Mac's HM_CONFIG names a Mac path the pod does not mount; the pod sets it to the gt-hm-config Secret's file only when Values.HMConfig mounts it"},
	cloudReportsEnv:  {drop: "the Mac's GT_CLOUD_REPORTS_DIR names the host wrapper's directory; the pod sets it to the mounted directory only when Values.CloudReportsHostPath mounts it, and otherwise the cloud step selects the Postgres source (gt-nlf1i6, gt-9936jc)"},
	cloudReleasesEnv: {drop: "the Mac's GT_CLOUD_RELEASES_DIR names the host wrapper's directory; the pod sets it to the mounted directory only when Values.CloudReleasesHostPath mounts it, and otherwise the cloud step selects the Postgres source (gt-nlf1i6, gt-9936jc)"},
	cloudOffEnv:      {drop: "the off markers belong to the host wrapper's directory, which the pod does not mount"},
	// The clock the maintenance windows read, and the town root and config
	// home the render mounts.
	timeZoneEnv:   {value: PodTimeZone},
	TownRootEnv:   {value: TownRootPath},
	ConfigHomeEnv: {value: manifestdata.LiveOpenShellConfigHome},
	// The Dolt endpoint, its client timeout and the backup root name the host's
	// data, which the pod reaches at the same names.
	doltServerHostEnv:      {keep: true},
	doltServerPortEnv:      {keep: true},
	doltPoolReadTimeoutEnv: {keep: true},
	doltBackupRootEnv:      {keep: true},
	// A plain provider setting beside the credentials, host-agnostic.
	awsRegionEnv: {keep: true},
}

// composeOnlyEnv maps every name the pod drops to the reason: each is a
// difference between the compose service's environment and the pod's.
var composeOnlyEnv = droppedEnv(podEnvDecisions)

// droppedEnv returns the names decisions drop, with their reasons.
func droppedEnv(decisions map[string]podEnvDecision) map[string]string {
	out := make(map[string]string)
	for name, d := range decisions {
		if d.drop != "" {
			out[name] = d.drop
		}
	}
	return out
}

// rehearsalSecrets are the deploy/daemon/secrets.yaml entries a rehearsal renders
// and mounts. It is an allowlist: an entry added to the manifest later is absent
// from a rehearsal until it is named here, so a rehearsal starts with the fewest
// credentials. It excludes the promote keys, jev.env, the landing token and the
// om token, which is write-capable.
var rehearsalSecrets = []string{RehearsalForgeTokenFile}

// Mount is one volume of the daemon pod: the volume's name, the pod path it
// appears at, and the town-root entries it carries.
type Mount struct {
	// Volume is the pod volume's name, which is the claim's name for a claim.
	Volume string
	// Path is where the pod mounts the volume.
	Path string
	// Entries are the town-root-relative paths the volume carries, in
	// internal/manifestdata's placeholder form. Only the town-state claim carries
	// any: a work root and a scratch directory hold nothing of the town.
	Entries []string
}

// townRootDirs are the directory names the manifest's rig rows are built from.
// The manifest spells one rig row, the bare repository; the canonical clone row
// is retired.
// The renderer imports only internal/manifestdata, so it passes the names in
// itself; TestMountsMatchTheTownStateManifest holds the rendered table equal to
// townstate.Default(), so a rename in internal/constants fails that test rather
// than the render.
var townRootDirs = manifestdata.DirNames{
	RepoGit: ".repo.git",
}

// Mounts is the daemon pod's mount table, in the order the pod mounts it. Its
// town-state entries are read from internal/manifestdata, so the volume seed and
// the pod cannot disagree; TestMountsMatchTheTownStateManifest reports any drift.
var Mounts = mountTable(manifestdata.Default(townRootDirs))

// mountTable is the pod's mount table for the split m. The town-state claim
// carries m's daemon-owned rows in m's order; the others carry nothing of the
// town.
func mountTable(m *manifestdata.Manifest) []Mount {
	return []Mount{
		{Volume: TownStateClaim, Path: TownRootPath, Entries: ownedBy(m, manifestdata.OwnerDaemon)},
		{Volume: LandingWorkClaim, Path: LandingWorkPath},
		{Volume: DoltBackupClaim, Path: DoltBackupPath},
		{Volume: TempVolume, Path: TempPath},
	}
}

// ownedBy returns the paths of m's rows owned by owner, in m's order.
func ownedBy(m *manifestdata.Manifest, owner manifestdata.Owner) []string {
	var paths []string
	for _, e := range m.Entries {
		if e.Owner == owner {
			paths = append(paths, e.Path)
		}
	}
	return paths
}

// Values is what the caller supplies.
type Values struct {
	// Namespace is the namespace every object lands in; DefaultNamespace when
	// empty. A rehearsal must name one, and not DefaultNamespace.
	Namespace string
	// Rehearsal renders the rehearsal pod instead of the live one: see the
	// package comment. It is refused a namespace the live render owns, the om
	// token, needs no ConfirmContainerStopped, mounts no landing work root, and
	// renders only rehearsalSecrets.
	Rehearsal bool
	// TownStateStorage is the town-state claim's requested size;
	// DefaultTownStateStorage when empty.
	TownStateStorage string
	// LandingWorkStorage is the landing-work claim's requested size;
	// DefaultLandingWorkStorage when empty.
	LandingWorkStorage string
	// DoltBackupStorage is the dolt-backup claim's requested size;
	// DefaultDoltBackupStorage when empty.
	DoltBackupStorage string
	// DoltBackupHostPath is the host directory the live pod mounts at
	// DoltBackupPath, read-write, in place of the dolt-backup claim. Set, the
	// render writes no dolt-backup claim, since the pod reads the directory the
	// Dolt container writes its backups to. Empty, the claim carries
	// the backups. It must equal DoltBackupPath, and a rehearsal refuses it.
	DoltBackupHostPath string
	// TownStateBackupHostPath is the host directory the live pod mounts
	// read-write at the same path, so the town-state backups land where the host
	// keeps them; a rehearsal mounts it read-only, since a rehearsal is the pod
	// that proves a restore. The mount is TownStateBackupVolume. Set,
	// the path must be clean, absolute and no other mount's path; empty, the pod
	// mounts nothing and the Deployment is the one before the volume.
	TownStateBackupHostPath string
	// CloudReportsHostPath is the host directory the cloud patrol writes its
	// reports to, and CloudReleasesHostPath the release bot's ledger directory,
	// each mounted read-only at the same path. Empty mounts nothing.
	CloudReportsHostPath  string
	CloudReleasesHostPath string
	// StorageClass is the claims' storage class; DefaultStorageClass when
	// empty.
	StorageClass string
	// ForgejoService and ForgejoNamespace name the Forgejo Service in the
	// control cluster the Service resolves to. Both empty take the default
	// pair; one empty is refused, since the name is composed from both.
	ForgejoService   string
	ForgejoNamespace string
	// Secrets are the entries of deploy/daemon/secrets.yaml's files list. One
	// Secret is rendered per entry, whether or not the Deployment mounts it: an
	// unclaimed entry still gets a Secret, holding the entry's name as an empty
	// placeholder key. A rehearsal renders only the entries rehearsalSecrets names.
	// The renderer never receives a secret's bytes.
	Secrets []manifestdata.SecretFile
	// PeopleEaterSecret is the name of the people-eater service's Secret; set,
	// the deployer-secret-names Role names it too.
	PeopleEaterSecret string
	// Image is the daemon reference read from deploy/values/images.yaml:
	// repo@sha256:<64 lowercase hex>. A tag is refused.
	Image string
	// ProxyImage is the image the two socat relays run, read from the registry
	// by the overseer: repo@sha256:<64 lowercase hex>, because a tag would run
	// what the registry holds at pull time. Set, a live pod carries
	// registry-proxy and gateway-proxy in its network namespace, relaying
	// 127.0.0.1:5001 and 127.0.0.1:28443 to the same ports on Values.HostGatewayIP.
	// Empty, the pod carries neither and the Deployment says so;
	// set with an empty HostGatewayIP, a live render is refused, since the relay
	// would name no host. A rehearsal never renders the relays, whatever this
	// field holds, but still refuses a tag.
	ProxyImage string
	// GatewayProxyCPU and RegistryProxyCPU are the two relay sidecars' CPU
	// shares, whole cores or millicores as cpuRE reads them, such as 250m. Empty
	// takes defaultGatewayProxyCPU (250m) and defaultRegistryProxyCPU (100m), the
	// figures that replace the 10m share which throttled the gateway relay in 86
	// percent of periods. A value cpuRE does not read is refused,
	// naming the field, with or without ProxyImage. Each relay keeps requests
	// equal to limits, so its share is promised rather than burst.
	GatewayProxyCPU  string
	RegistryProxyCPU string
	// PolecatImage is the sandbox image of the daemon's pair, by digest: repo@sha256:
	// <64 lowercase hex>, as ProxyImage is, since a tag would name whatever the
	// registry holds at pull time. Set, the pod template carries it as the
	// gastown.dev/polecat-image annotation, and a read-only downward-API file
	// projects it at PolecatImagePath. The daemon does not read the file yet, and no
	// environment variable carries the value: the file is where the value lives, and
	// a later bead reads it. Empty, the pod carries neither the annotation nor the
	// file. A tag is refused, a rehearsal included.
	PolecatImage string
	// Env is the container's environment: the kept entries of the map the compose
	// writer renders (ComposeSpec.Env in internal/templates/daemon_compose.go).
	// Each name is decided by podEnvDecisions: kept, set by the pod itself, or
	// dropped with a reason (composeOnlyEnv). A name the pod sets or drops is
	// refused, a name with no decision is refused, and so is a value that looks
	// like a secret.
	Env map[string]string
	// OMToken mounts the OMTokenFile Secret and passes --om-token-file at
	// manifestdata.LiveOMTokenPath, as a live compose spec with OMTokenFile does.
	OMToken bool
	// CloudCheckKey mounts the operator's gt-cloud-check-gcp Secret at
	// CloudCheckKeyPath. The command render sets it only when the operator's
	// config directory holds the key file the Secret is created from, so a pod
	// never waits on a Secret that was not created. A rehearsal
	// never mounts it.
	CloudCheckKey bool
	// DeepSeekBalanceKey mounts the operator's gt-deepseek-balance Secret at
	// DeepSeekBalancePath, the deepseek_balance patrol's default key file. The
	// command render sets it only when the operator's config directory holds the
	// deepseek.env file the Secret is created from, so a pod never waits on a
	// Secret that was not created; a town without the key runs the patrol
	// unconfigured, which logs one line and fetches nothing. A
	// rehearsal never mounts it.
	DeepSeekBalanceKey bool
	// SMTPPassword mounts the gt-smtp Secret at SMTPSecretPath, the default SMTP
	// password file. Set it only when the operator has the smtp.env file the Secret
	// is created from. A rehearsal never mounts it.
	SMTPPassword bool
	// HMConfig mounts the gt-hm-config Secret at HMConfigPath and sets HM_CONFIG to
	// that path, so hm reads the derived config whose database and embedder and
	// reranker URLs name the host. The command render sets it only when the derived
	// file exists under the town root, so the pod never waits on a Secret that was
	// not created, and a rehearsal never mounts it.
	HMConfig bool
	// ForgeHost is the forge host:port the pod's git asks. Set, the pod mounts
	// the ForgeTokenFile Secret and passes --forge-host and
	// --forge-token-file, as a live compose spec with ForgeHost does.
	ForgeHost string
	// CPU and Memory are the container's share, and both are required: requests
	// equal limits unless CPURequest lowers the request. The renderer has no
	// default for either, because no source records a figure. The live compose
	// file's daemon service
	// (internal/templates/daemon_compose.go, daemonComposeBody) sets no cpus or
	// mem_limit, so the container may use the whole host and there is no compose
	// value to copy; and the daemon's resource sampler file
	// (<town>/.runtime/metrics/resources, internal/metrics/source_resources.go)
	// held no rows when this renderer was written, so there is no measured use
	// either. A default would be a guess: the caller passes the measured share.
	CPU    string
	Memory string
	// CPURequest is the daemon container's CPU request as cpuRE reads it. Empty, it
	// equals the limit, Values.CPU; below it, the container is Burstable. A value
	// cpuRE does not read, or one above Values.CPU in millicores, is refused.
	CPURequest string
	// TerminationGraceSeconds is the pod's terminationGracePeriodSeconds.
	// DefaultTerminationGraceSeconds when zero; MinimumTerminationGraceSeconds is
	// the floor.
	TerminationGraceSeconds int
	// ConfirmContainerStopped is the operator's acknowledgement that the Docker
	// Desktop container is stopped. The live render refuses without it: only one
	// of the container and the pod may own the town. A rehearsal
	// does not need it, because it never owns the town.
	ConfirmContainerStopped bool
	// HostGatewayIP is the address the control cluster's nodes reach the host
	// at, read by the overseer from the control VM. A live pod's hostAliases maps
	// DoltHostName to it, so the settings' Dolt endpoint keeps the compose
	// value. A loopback or unspecified IPv4 address, an IPv6 address and text
	// that is not an address are refused: none names another machine. Empty, or
	// a rehearsal, renders no alias, and the Deployment says so in a comment.
	HostGatewayIP string
	// Dashboard renders the dashboard beside the daemon: a Deployment named
	// DashboardName on the town-state claim, read-only, and a ClusterIP Service on
	// DashboardPort. It mounts the viewer token, so Secrets must name the
	// forgejo-viewer.env entry. A rehearsal refuses it: the dashboard is a
	// live-pod piece.
	Dashboard bool
	// BdGatewayURL points the dashboard's bd forwarder at the bd gateway: the
	// dashboard carries BD_GATEWAY_URL and BD_GATEWAY_TOKEN_FILE, and mounts its
	// own read-class token Secret (BdGatewayDashboardSecretName) read-only. The
	// Secret is named, never created. Empty, the dashboard renders byte-identical to
	// the render without it. Set, Dashboard must be set, and the URL must be http or
	// https with a host and no user information (bdgateway.go).
	BdGatewayURL string
	// BdGatewayPushURL points the dashboard's bd pusher at the gateway's push
	// Service, which publishes a pod that is not ready, so the dashboard carries
	// BD_GATEWAY_PUSH_URL beside its gateway pair. Empty, the dashboard renders
	// byte-identical to the render without it. Set, it needs Dashboard and the
	// gateway workload, which renders the push Service, and a URL of the gateway
	// URL's form.
	BdGatewayPushURL string
	// BdGatewayServicePolicyApplied is the operator's attestation that the Service
	// admission policy in deploy/k8s/bd-gateway-service-admission.yaml is applied
	// to the cluster. The render cannot verify the cluster, so a push URL is
	// refused unless this is set or Values.IncludeStatic puts that policy in the
	// same render: the push URL sends the gateway's bearer token over plain http to
	// a Service name the policy guards. Default false.
	BdGatewayServicePolicyApplied bool
	// Tracker renders the trackerd Deployment beside the daemon and the
	// dashboard: trackerd on loopback from Values.Image, and a socat relay from
	// Values.ProxyImage that publishes it on TrackerPort. It needs
	// TrackerDSNSecret and refuses an empty ProxyImage, since the relay has no
	// image without it; a rehearsal refuses it, as it refuses the dashboard. Set,
	// the daemon container also carries TRACKER_URL, the Service's URL, unless
	// NoTrackerURL holds it back.
	Tracker bool
	// TrackerDSNSecret is the name of the Secret whose dsn key holds the tracker's
	// connection string; the trackerd container reads it into TRACKER_DSN. The DSN
	// itself never reaches the render. Set without Tracker it is refused, since
	// nothing would read it.
	TrackerDSNSecret string
	// NoTrackerURL keeps the daemon container from carrying TRACKER_URL while
	// trackerd renders, so a town that runs trackerd but has not pointed its daemon
	// at it can still be rendered: a roll would otherwise point every wrapped bd at
	// trackerd. The switch sits in the environment the dashboard shares, so the
	// dashboard drops TRACKER_URL too. Set without Tracker it is refused, naming both
	// fields, since nothing would read it.
	NoTrackerURL bool
	// TrackerBackup renders the nightly dump beside the tracker: a CronJob that runs
	// trackerbackup in TrackerBackupImage against the DSN Secret trackerd reads, and
	// the claim the dumps land on. It needs Tracker, since it reads the DSN the
	// tracker reads; a rehearsal refuses Tracker, so it cannot carry this either.
	TrackerBackup bool
	// TrackerBackupImage is the postgres image the dump runs in, named by the
	// caller. Its pg_dump must match the server's major version. There is no
	// default, and the render does not check its form.
	TrackerBackupImage string
	// TrackerBackupStorage is the dump claim's requested size;
	// DefaultTrackerBackupStorage when empty.
	TrackerBackupStorage string
	// TrackerBackupSchedule is the CronJob's cron expression;
	// DefaultTrackerBackupSchedule when empty. The render does not check it: the
	// API server refuses a malformed one at apply.
	TrackerBackupSchedule string
	// TrackerBackupHostPath is the host directory the dump pod mounts at
	// TrackerBackupPath in place of the tracker-backup claim. Set with
	// TrackerBackup, the render writes no tracker-backup claim and no reader Pod;
	// the path must be absolute.
	TrackerBackupHostPath string
	// DaemonBdGatewayURL is the bd gateway's base URL the daemon's forwarder calls.
	// Empty renders no gateway. It is for the live pod only, since a rehearsal
	// mounts no token. The dashboard's Values.BdGatewayURL is separate.
	DaemonBdGatewayURL string
	// DaemonBdGatewayPushURL points the daemon's workspace pusher at the gateway's
	// push Service, which publishes a pod that is not ready, so the pusher reaches
	// the listener while the gateway's readiness is still false: the daemon carries
	// BD_GATEWAY_PUSH_URL beside its gateway pair. Empty, the daemon renders
	// byte-identical to the render without it. It is for the live pod only, as
	// DaemonBdGatewayURL is, needs the gateway workload, and takes a URL of the
	// gateway URL's form.
	DaemonBdGatewayPushURL string
	// BdGatewayImage is the bd gateway's image, by digest (repo@sha256:<64 lowercase
	// hex>), as deploy/values/images.yaml writes it. Set, Build renders the gateway
	// Deployment, its Service and its workspace claim; a tag is refused. Empty renders
	// none of them, and the manifests are the ones they were before the gateway.
	BdGatewayImage string
	// BdGatewayTokenSecret names the Secret that holds the gateway's tokens. Its
	// entries are mounted read-only in the gateway's token directory. Required with
	// BdGatewayImage. The Secret is named, never created: the operator creates it.
	BdGatewayTokenSecret string
	// BdGatewayDoltCredentialSecret names the Secret that holds the gateway's Dolt
	// credential file, the user and password bd presents to Dolt. Set, the render
	// mounts the credential key through a 0600 copy and hands the gateway
	// --dolt-credential-file. Empty renders the gateway it was without one, byte for
	// byte. The Secret is named, never created, and it is read only with
	// BdGatewayImage, which renders the gateway pod.
	BdGatewayDoltCredentialSecret string
	// BdGatewayDoltSQLCredentialSecret names the Secret whose key `credentials` holds the
	// Dolt user and password the gateway runs the sql verb as. The render names it and never
	// creates or reads it. It needs BdGatewayImage, which renders the gateway pod that
	// carries it, and a rehearsal refuses it. Empty renders as before.
	BdGatewayDoltSQLCredentialSecret string
	// BdGatewayRequireDoltSQLCredential makes a sql call refuse when no credential is
	// configured. It needs BdGatewayDoltSQLCredentialSecret, since a gateway that could
	// never run sql would refuse every sql call. False renders as before.
	BdGatewayRequireDoltSQLCredential bool
	// BdGatewayTrackerTokenSecret names the Secret of the token the gateway's shim presents
	// to trackerd. Set, the gateway carries the three TRACKER_ settings; empty renders as before.
	BdGatewayTrackerTokenSecret string
	// BdGatewayReservedActorsSecret names the Secret whose key reserved-actors.json lists
	// the actors reserved to the operator. The render names it and never creates or reads
	// it; empty renders as before.
	BdGatewayReservedActorsSecret string
	// DaemonTrackerTokenSecret names the Secret whose token key every container that
	// carries TRACKER_URL presents to trackerd. It needs Tracker and refuses NoTrackerURL.
	DaemonTrackerTokenSecret string
	// BdGatewayMaxConcurrent is the gateway's concurrency cap across all its pods. Each
	// pod renders it as --max-concurrent, the total divided by the replica count and
	// rounded up, so the total is what Dolt serves whatever the replica count. Zero
	// means the gateway's own default of 8 in total: at one pod the flag stays off and
	// the gateway applies 8, and at two pods each renders 4. A negative value is
	// refused. It is read only with BdGatewayImage.
	BdGatewayMaxConcurrent int
	// BdGatewayHeapProfileBytes is the heap in use, in bytes, at which the gateway
	// writes a heap profile into its call log directory, rendered as
	// --heap-profile-bytes on the serve command. Zero leaves the flag off, so no
	// profile is written. A negative value is refused. It reaches the cluster only
	// through the deployer's plan and apply.
	BdGatewayHeapProfileBytes int
	// BdGatewayReplicas is the gateway Deployment's replica count. Zero means one, the
	// default a render keeps until an operator sets two; a value above two or below
	// zero is refused, with or without BdGatewayImage. The count is rendered only with
	// BdGatewayImage. Two pods share the gateway's claims and serve from one Service,
	// as gt-yz0s8v checked and bdgateway_workload.go describes.
	BdGatewayReplicas int
	// BdGatewayCPURequest is the bd gateway container's CPU request, whole cores or
	// millicores as cpuRE reads them, such as 4 or 500m. It sets requests.cpu only:
	// the gateway carries no CPU limit, so it is Burstable and is not throttled under
	// contention. Empty renders no resources, as the gateway did before the request.
	// A value cpuRE does not read is refused, with or without BdGatewayImage.
	BdGatewayCPURequest string
	// BdGatewayMemoryRequest is the bd gateway container's memory request, a quantity such
	// as 2Gi, which bdgateway.go reads. Empty renders none. This change reaches the cluster
	// only through the deployer's plan and apply; no apply happens in this bead.
	BdGatewayMemoryRequest string
	// BdGatewayMemoryLimit is the gateway container's memory limit, read and refused as the
	// request is, and never below it. Empty renders none. This change reaches the cluster
	// only through the deployer's plan and apply; no apply happens in this bead.
	BdGatewayMemoryLimit string
	// BdGatewayGoMemLimit is the gateway container's GOMEMLIMIT, a Go runtime soft heap limit
	// such as 7GiB, empty by default; it reaches the cluster only through the deployer's plan and apply.
	BdGatewayGoMemLimit string
	// BdGatewayChildMemoryLimit is the memory limit each bd child gets as GOMEMLIMIT.
	// A later bead renders it as `--child-memory-limit` on the serve command. Empty means
	// none; it reaches the cluster only through the deployer's plan and apply.
	BdGatewayChildMemoryLimit string
	// DashboardCPURequest is the dashboard container's CPU request, whole cores or
	// millicores as cpuRE reads them, such as 2 or 100m. It sets requests.cpu only:
	// the dashboard carries no CPU limit, so it is Burstable and is not throttled
	// under contention. Empty renders no resources, as the dashboard did before the
	// request. A value cpuRE does not read is refused, with or without Dashboard.
	DashboardCPURequest string
	// DashboardMemoryRequest is the dashboard container's memory request, a
	// quantity such as 512Mi as storageRE reads it. It sets requests.memory only:
	// the dashboard carries no memory limit. Empty renders no memory request. A
	// value storageRE does not read is refused, with or without Dashboard.
	DashboardMemoryRequest string
	// IncludeStatic renders the six static control-cluster manifests
	// (deploy/k8s/static.go) right after the ServiceAccount: the cluster-scoped
	// objects first, then the namespaced ones, each as its reviewed bytes. Off by
	// default, so a render without it is the stream it was before the static set. A
	// namespaced document outside this render's namespace, the sweep's or
	// Forgejo's is refused, judged by the bytes Render writes.
	IncludeStatic bool
	// staticSource replaces k8s.Static when Build reads the static set. Only a
	// test sets it, to drive the refusal of a source that cannot be read; k8s.Static
	// cannot fail, so no caller's render reaches that branch.
	staticSource func() ([]k8s.StaticObject, error)
}

// Manifests is what Build returns, in the order Render writes it. The dashboard,
// tracker, tracker-backup and bd gateway objects are zero unless Values.Dashboard,
// Values.Tracker, Values.TrackerBackup or Values.BdGatewayImage is set. The
// dolt-backup claim is nil when Values.DoltBackupHostPath replaces it, and the
// tracker-backup claim is zero when Values.TrackerBackupHostPath replaces it.
type Manifests struct {
	Namespace      Namespace
	ServiceAccount ServiceAccount

	// Static is the static control-cluster set Values.IncludeStatic renders,
	// cluster-scoped objects first, each document as its original bytes. Empty
	// unless Values.IncludeStatic is set.
	Static []k8s.StaticObject

	TownStateClaim       PersistentVolumeClaim
	LandingWorkClaim     PersistentVolumeClaim
	DoltBackupClaim      *PersistentVolumeClaim
	TrackerBackupClaim   PersistentVolumeClaim
	BdGatewayClaim       PersistentVolumeClaim
	BdGatewayLogClaim    PersistentVolumeClaim
	ForgejoService       Service
	DashboardService     Service
	TrackerService       Service
	BdGatewayService     Service
	BdGatewayPushService Service
	Secrets              []Secret
	// SecretNamesRole grants DeployerGroup get on the Secret names it lists, and
	// SecretNamesBinding binds it. Both are zero when it lists none.
	SecretNamesRole      Role
	SecretNamesBinding   RoleBinding
	Deployment           Deployment
	DashboardDeployment  Deployment
	TrackerDeployment    Deployment
	BdGatewayDeployment  Deployment
	TrackerBackupCronJob CronJob
	SweepRoleBinding     RoleBinding
	CacheTrimRoleBinding RoleBinding
	SweepReaderBinding   ClusterRoleBinding
}

// Build returns the manifests for v, or the reason v cannot be rendered.
func Build(v Values) (Manifests, error) {
	v = v.withDefaults()
	if err := v.validate(); err != nil {
		return Manifests{}, err
	}
	namespace := v.Namespace
	if namespace == "" {
		namespace = DefaultNamespace
	}
	if v.Rehearsal {
		v.Secrets = rehearsalFiles(v.Secrets)
	}

	// The dashboard is built before the daemon's Deployment, so a viewer entry the
	// pod cannot mount is refused as the dashboard's, naming the entry.
	var dashboard Deployment
	if v.Dashboard {
		dash, err := dashboardDeployment(v, namespace)
		if err != nil {
			return Manifests{}, err
		}
		dashboard = dash
	}
	// The tracker pod is built only when its values are: validateTracker has
	// already refused a tracker with no DSN Secret or no relay image.
	var tracker Deployment
	if v.Tracker {
		tracker = trackerDeployment(v, namespace)
	}
	deploy, err := deployment(v, namespace)
	if err != nil {
		return Manifests{}, err
	}
	m := Manifests{
		Namespace: Namespace{
			TypeMeta: TypeMeta{APIVersion: "v1", Kind: "Namespace"},
			Metadata: ObjectMeta{Name: namespace, Labels: labels()},
		},
		ServiceAccount: ServiceAccount{
			TypeMeta: TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
			Metadata: objectMeta(ServiceAccountName, namespace),
		},
		TownStateClaim:   claim(TownStateClaim, namespace, v.TownStateStorage, v.StorageClass),
		LandingWorkClaim: claim(LandingWorkClaim, namespace, v.LandingWorkStorage, v.StorageClass),
		ForgejoService: Service{
			TypeMeta: TypeMeta{APIVersion: "v1", Kind: "Service"},
			Metadata: objectMeta(ForgejoName, namespace),
			Spec: ServiceSpec{
				Type:         "ExternalName",
				ExternalName: v.ForgejoService + "." + v.ForgejoNamespace + ".svc.cluster.local",
				Ports:        []ServicePort{{Name: "http", Port: ForgejoPort, Protocol: "TCP"}},
			},
		},
		Secrets:    make([]Secret, 0, len(v.Secrets)),
		Deployment: deploy,
	}
	// Render writes Static right after the ServiceAccount, so Build fixes its
	// order here and refuses a namespaced object outside the namespaces this
	// render may touch before any of them reach the stream.
	if v.IncludeStatic {
		source := v.staticSource
		if source == nil {
			source = k8s.Static
		}
		static, err := staticObjects(source, namespace)
		if err != nil {
			return Manifests{}, err
		}
		m.Static = static
	}
	if v.Dashboard {
		m.DashboardService = dashboardService(namespace)
		m.DashboardDeployment = dashboard
	}
	if v.Tracker {
		m.TrackerService = trackerService(namespace)
		m.TrackerDeployment = tracker
	}
	if v.TrackerBackup {
		// A host path replaces the claim, so none is rendered.
		if v.TrackerBackupHostPath == "" {
			m.TrackerBackupClaim = claim(TrackerBackupClaim, namespace, v.TrackerBackupStorage, v.StorageClass)
		}
		m.TrackerBackupCronJob = trackerBackupCronJob(v, namespace)
	}
	// The gateway is rendered only when its image is set; validateBdGatewayWorkload
	// has already refused an image that is not a digest, or a missing token Secret.
	if v.BdGatewayImage != "" {
		m.BdGatewayClaim = claim(BdGatewayWorkspaceClaim, namespace, BdGatewayWorkspaceSize, v.StorageClass)
		m.BdGatewayLogClaim = claim(BdGatewayLogClaim, namespace, BdGatewayLogSize, v.StorageClass)
		m.BdGatewayService = bdGatewayService(namespace)
		m.BdGatewayPushService = bdGatewayPushService(namespace)
		m.BdGatewayDeployment = bdGatewayDeployment(v, namespace)
	}
	// A host path replaces the dolt-backup claim, so the claim is not rendered:
	// the pod mounts the directory the backups are written to.
	if v.DoltBackupHostPath == "" {
		c := claim(DoltBackupClaim, namespace, v.DoltBackupStorage, v.StorageClass)
		m.DoltBackupClaim = &c
	}
	// A rehearsal binds no sweep or cache-trim role, so the render grants its pod
	// no Job in gt-sweeps and no CI cache access. Its bindings stay zero, and
	// Render writes only the bindings that are set.
	if !v.Rehearsal {
		m.SweepRoleBinding = roleBinding(Name+"-"+SweepRole, SweepNamespace, SweepRole, namespace)
		m.CacheTrimRoleBinding = roleBinding(Name+"-"+CacheTrimRole, CacheTrimNamespace, CacheTrimRole, namespace)
		m.SweepReaderBinding = clusterRoleBinding(Name+"-"+SweepReaderRole, SweepReaderRole, namespace)
	}
	for _, file := range v.Secrets {
		m.Secrets = append(m.Secrets, secret(file, namespace))
	}
	if v.CloudCheckKey {
		m.Secrets = append(m.Secrets, cloudCheckKeySecret(namespace))
	}
	if v.DeepSeekBalanceKey {
		m.Secrets = append(m.Secrets, deepSeekBalanceKeySecret(namespace))
	}
	if v.SMTPPassword {
		m.Secrets = append(m.Secrets, smtpPasswordSecret(namespace))
	}
	if v.HMConfig {
		m.Secrets = append(m.Secrets, hmConfigSecret(namespace))
	}
	// A rehearsal carries no openshell config: its gateway calls are not the live
	// seats', and rehearsalSecrets keeps it to the fewest credentials.
	if !v.Rehearsal {
		m.Secrets = append(m.Secrets, openShellSecret(namespace))
	}
	// The deployer reads the render's Secrets and the bd-gateway Secrets by name.
	names := append(secretNames(m.Secrets), bdGatewaySecretNames(v)...)
	if v.PeopleEaterSecret != "" {
		names = append(names, v.PeopleEaterSecret)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) > 0 {
		m.SecretNamesRole = Role{
			TypeMeta: TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "Role"},
			Metadata: objectMeta(SecretNamesRole, namespace),
			Rules: []PolicyRule{{
				APIGroups:     []string{""},
				Resources:     []string{"secrets"},
				Verbs:         []string{"get"},
				ResourceNames: names,
			}},
		}
		m.SecretNamesBinding = RoleBinding{
			TypeMeta: TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "RoleBinding"},
			Metadata: objectMeta(SecretNamesRole, namespace),
			RoleRef:  RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: SecretNamesRole},
			Subjects: []Subject{{Kind: "Group", Name: DeployerGroup}},
		}
	}
	return m, nil
}

// secretNames is the names of secrets, sorted and without duplicates: the
// resourceNames the named-Secrets read Role grants.
func secretNames(secrets []Secret) []string {
	names := make([]string, 0, len(secrets))
	seen := make(map[string]bool, len(secrets))
	for _, s := range secrets {
		name := s.Metadata.Name
		if seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// rehearsalFiles is the part of files a rehearsal renders, in the manifest's
// order: the entries rehearsalSecrets names.
func rehearsalFiles(files []manifestdata.SecretFile) []manifestdata.SecretFile {
	out := make([]manifestdata.SecretFile, 0, len(files))
	for _, file := range files {
		for _, name := range rehearsalSecrets {
			if file.Name == name {
				out = append(out, file)
				break
			}
		}
	}
	return out
}

// claim is a claim of size, on class, named name in namespace. On the class
// whose provisioner does not enforce the size it carries SizeEnforcedAnnotation,
// so an operator reading the claim is not surprised by the volume outgrowing it.
func claim(name, namespace, size, class string) PersistentVolumeClaim {
	c := PersistentVolumeClaim{
		TypeMeta: TypeMeta{APIVersion: "v1", Kind: "PersistentVolumeClaim"},
		Metadata: objectMeta(name, namespace),
		Spec: PVCSpec{
			AccessModes:      []string{"ReadWriteOnce"},
			StorageClassName: class,
			Resources:        ResourceRequirements{Requests: map[string]string{"storage": size}},
		},
	}
	if class == DefaultStorageClass {
		c.Metadata.Annotations = map[string]string{SizeEnforcedAnnotation: sizeNotEnforced}
	}
	return c
}

// secret is the Secret for one manifest entry: the entry's name as a key whose
// value is empty, so a deployment mounts the file by the key and the operator
// has a placeholder to fill.
func secret(file manifestdata.SecretFile, namespace string) Secret {
	return Secret{
		TypeMeta: TypeMeta{APIVersion: "v1", Kind: "Secret"},
		Metadata: ObjectMeta{
			Name:        SecretNamePrefix + file.Name,
			Namespace:   namespace,
			Labels:      labels(),
			Annotations: map[string]string{SourceFileAnnotation: file.Name},
		},
		Type:       "Opaque",
		StringData: map[string]string{file.Name: ""},
	}
}

// cloudCheckKeySecret is the placeholder Secret for the cloud check's key: the
// operator's own Secret (CloudCheckKeySecretName) is created outside the render
// from CloudCheckKeyFile, and the source annotation lets the command print that
// create line with the key the pod reads.
func cloudCheckKeySecret(namespace string) Secret {
	return Secret{
		TypeMeta: TypeMeta{APIVersion: "v1", Kind: "Secret"},
		Metadata: ObjectMeta{
			Name:        CloudCheckKeySecretName,
			Namespace:   namespace,
			Labels:      labels(),
			Annotations: map[string]string{SourceFileAnnotation: CloudCheckKeyFile},
		},
		Type:       "Opaque",
		StringData: map[string]string{CloudCheckKeyKey: ""},
	}
}

// deepSeekBalanceKeySecret is the placeholder Secret for the DeepSeek balance
// key: the operator's own Secret (DeepSeekBalanceSecretName) is created outside
// the render from DeepSeekBalanceFile, and the source annotation lets the
// command print that create line with the data key the patrol reads. The key's
// content is never in the manifest.
func deepSeekBalanceKeySecret(namespace string) Secret {
	return Secret{
		TypeMeta: TypeMeta{APIVersion: "v1", Kind: "Secret"},
		Metadata: ObjectMeta{
			Name:        DeepSeekBalanceSecretName,
			Namespace:   namespace,
			Labels:      labels(),
			Annotations: map[string]string{SourceFileAnnotation: DeepSeekBalanceFile},
		},
		Type:       "Opaque",
		StringData: map[string]string{DeepSeekBalanceKey: ""},
	}
}

// smtpPasswordSecret is the placeholder Secret for the SMTP password; its source
// annotation lets the command print the create line. The password is never in
// the manifest.
func smtpPasswordSecret(namespace string) Secret {
	return Secret{
		TypeMeta: TypeMeta{APIVersion: "v1", Kind: "Secret"},
		Metadata: ObjectMeta{
			Name:        SMTPSecretName,
			Namespace:   namespace,
			Labels:      labels(),
			Annotations: map[string]string{SourceFileAnnotation: SMTPSecretFile},
		},
		Type:       "Opaque",
		StringData: map[string]string{SMTPSecretKey: ""},
	}
}

// hmConfigSecret is the placeholder Secret for the derived hm config: the
// operator's own gt-hm-config Secret is created outside the render from
// HMConfigSource, and the source annotation lets the command print that create
// line. The key's content is never in the manifest.
func hmConfigSecret(namespace string) Secret {
	return Secret{
		TypeMeta: TypeMeta{APIVersion: "v1", Kind: "Secret"},
		Metadata: ObjectMeta{
			Name:        HMConfigSecretName,
			Namespace:   namespace,
			Labels:      labels(),
			Annotations: map[string]string{SourceFileAnnotation: HMConfigSource},
		},
		Type:       "Opaque",
		StringData: map[string]string{HMConfigKey: ""},
	}
}

// openShellKeys is one key of the daemon-openshell Secret per file of the
// openshell config tree (~/.config/openshell). A Secret key cannot hold a slash,
// so a folder separator is written as openShellKeySep, and openShellVolume maps
// each key back to its nested path. This table is the one place the tree's files
// are written down; no test reads the live directory.
var openShellKeys = []string{
	"gateway.toml",
	"active_gateway",
	"gateways__k8s__metadata.json",
	"gateways__k8s__last_sandbox",
	"gateways__k8s__mtls__ca.crt",
	"gateways__k8s__mtls__tls.crt",
	"gateways__k8s__mtls__tls.key",
	"gateways__openshell__metadata.json",
	"gateways__openshell__mtls__ca.crt",
	"gateways__openshell__mtls__tls.crt",
	"gateways__openshell__mtls__tls.key",
}

// openShellKeySep stands in for a folder separator in a Secret key.
const openShellKeySep = "__"

// openShellSecretName is the Secret the pod mounts the openshell config from, and
// openShellVolumeName its pod volume.
var (
	openShellSecretName = SecretNamePrefix + manifestdata.OpenShellEntry.Name
	openShellVolumeName = secretVolumeName(manifestdata.OpenShellEntry.Name)
)

// openShellSecret is the daemon-openshell Secret: one placeholder key per file of
// the openshell config tree, filled by the operator. The sandbox seats' gateway
// calls are served by the mount this Secret backs.
func openShellSecret(namespace string) Secret {
	keys := make(map[string]string, len(openShellKeys))
	for _, key := range openShellKeys {
		keys[key] = ""
	}
	return Secret{
		TypeMeta: TypeMeta{APIVersion: "v1", Kind: "Secret"},
		Metadata: ObjectMeta{
			Name:        openShellSecretName,
			Namespace:   namespace,
			Labels:      labels(),
			Annotations: map[string]string{SourceFileAnnotation: manifestdata.OpenShellEntry.Name},
		},
		Type:       "Opaque",
		StringData: keys,
	}
}

// openShellVolume is the Secret volume of the openshell config: each key at its
// nested path, and every file at 0400 so the tls.key files stay private in the
// pod (the YAML carries that mode in decimal, 256).
func openShellVolume() Volume {
	items := make([]KeyToPath, 0, len(openShellKeys))
	for _, key := range openShellKeys {
		items = append(items, KeyToPath{Key: key, Path: strings.ReplaceAll(key, openShellKeySep, "/")})
	}
	// 0400 is readable by root alone. The daemon image's final stage has no USER,
	// so the pod runs as root and reads it; a USER in the image needs an fsGroup
	// and 0440 instead (TestOpenShellModeFitsTheImageUser holds this).
	mode := int32(0o400)
	return Volume{
		Name:   openShellVolumeName,
		Secret: &SecretVolumeSource{SecretName: openShellSecretName, DefaultMode: &mode, Items: items},
	}
}

// openShellMount is the read-only mount of the openshell config at the path
// ConfigHomeEnv names beneath, so the daemon's openshell finds the gateways
// there.
func openShellMount() VolumeMount {
	return VolumeMount{Name: openShellVolumeName, MountPath: manifestdata.LiveOpenShellConfigPath, ReadOnly: true}
}

// roleBinding binds the pod's service account to role in namespace, named name.
// A RoleBinding may name a service account of another namespace, which is how
// the pod in Values.Namespace reads the sweep's grants in the sweep's own
// namespaces.
func roleBinding(name, namespace, role, serviceAccountNamespace string) RoleBinding {
	return RoleBinding{
		TypeMeta: TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "RoleBinding"},
		Metadata: objectMeta(name, namespace),
		RoleRef:  RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: role},
		Subjects: []Subject{{Kind: "ServiceAccount", Name: ServiceAccountName, Namespace: serviceAccountNamespace}},
	}
}

// clusterRoleBinding binds the pod's service account to role, a ClusterRole.
func clusterRoleBinding(name, role, serviceAccountNamespace string) ClusterRoleBinding {
	return ClusterRoleBinding{
		TypeMeta: TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRoleBinding"},
		Metadata: objectMeta(name, ""),
		RoleRef:  RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: role},
		Subjects: []Subject{{Kind: "ServiceAccount", Name: ServiceAccountName, Namespace: serviceAccountNamespace}},
	}
}

// deployment is the daemon pod: one replica under Recreate, as the container is
// one service that owns the town's volume. Its owner annotation names the pod as
// the town's owner, or a rehearsal, which owns nothing. A live pod's hostAliases
// maps DoltHostName to Values.HostGatewayIP when it is set. A rehearsal carries
// no alias, so it cannot reach the live host's Dolt server, and the rendered
// Deployment opens with noHostAliasComment whenever the pod carries none.
// Values.ProxyImage decides the relay sidecars (see proxyContainers); when it is
// empty the Deployment opens with noProxyComment.
func deployment(v Values, namespace string) (Deployment, error) {
	owner := TownOwnerPod
	if v.Rehearsal {
		owner = TownOwnerRehearsal
	}
	grace := int64(v.TerminationGraceSeconds)
	// The pause container is PID 1 of the shared namespace and reaps the orphans
	// the daemon's finished commands leave; the pod held 352 zombies with the
	// daemon as PID 1 and no init.
	shareProcessNamespace := true
	vols, err := volumes(v)
	if err != nil {
		return Deployment{}, err
	}
	pod := PodSpec{
		ServiceAccountName:            ServiceAccountName,
		TerminationGracePeriodSeconds: &grace,
		ShareProcessNamespace:         &shareProcessNamespace,
		InitContainers:                append(daemonTrackerInits(v), proxyContainers(v)...),
		Containers:                    []Container{daemonContainer(v)},
		Volumes:                       vols,
	}
	pod.HostAliases = hostAliases(v)
	template := PodTemplateMeta{Labels: labels()}
	if v.PolecatImage != "" {
		template.Annotations = map[string]string{PolecatImageAnnotation: v.PolecatImage}
	}
	d := Deployment{
		TypeMeta: TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		Metadata: ObjectMeta{
			Name:        Name,
			Namespace:   namespace,
			Labels:      labels(),
			Annotations: map[string]string{TownOwnerAnnotation: owner},
		},
		Spec: DeploymentSpec{
			Replicas: 1,
			Strategy: DeploymentStrategy{Type: "Recreate"},
			Selector: LabelSelector{MatchLabels: selectorLabels()},
			Template: PodTemplate{
				Metadata: template,
				Spec:     pod,
			},
		},
	}
	// The Deployment always names the claude beads root (noClaudeBeadsComment).
	var heads []string
	if v.ProxyImage == "" {
		heads = append(heads, noProxyComment)
	}
	heads = append(heads, noClaudeBeadsComment)
	d.headComment = strings.Join(heads, "\n")
	return d, nil
}

// proxyContainers are the two relays the compose override runs beside the
// daemon. Every container of a pod shares one network namespace, so each relay
// listens on 127.0.0.1 where the daemon reaches it and forwards to the host
// gateway. A rehearsal reaches neither the live gateway nor the registry, so it
// renders no relay even when Values.ProxyImage is set.
//
// The relays are native sidecars (init containers with restartPolicy Always), not
// regular containers: the kubelet sends a regular container the daemon's SIGTERM
// at once, so the gateway can go away while the daemon still drains its slings.
// The kubelet stops a native sidecar only after every regular
// container has exited, so the relays outlive the drain. The control cluster runs
// Kubernetes 1.35, where the form is GA.
func proxyContainers(v Values) []Container {
	if v.Rehearsal || v.ProxyImage == "" {
		return nil
	}
	return []Container{
		proxyContainer(RegistryProxyContainer, v.ProxyImage, v.HostGatewayIP, RegistryProxyPort, v.RegistryProxyCPU),
		proxyContainer(GatewayProxyContainer, v.ProxyImage, v.HostGatewayIP, GatewayProxyPort, v.GatewayProxyCPU),
	}
}

// daemonTrackerInits is the init container that copies the token to the emptyDir at
// mode 0600, as the gateway's copy does; none when no Secret is named.
func daemonTrackerInits(v Values) []Container {
	if v.DaemonTrackerTokenSecret == "" {
		return nil
	}
	allowEscalation := false
	return []Container{{
		Name:            daemonTrackerTokenInit,
		Image:           v.ProxyImage,
		Command:         []string{"sh", "-c", "cp /tracker-secrets/* /tracker/ && chmod 0600 /tracker/*"},
		SecurityContext: &ContainerSecurityContext{AllowPrivilegeEscalation: &allowEscalation},
		VolumeMounts: []VolumeMount{
			{Name: daemonTrackerTokenSecretVolume, MountPath: "/tracker-secrets", ReadOnly: true},
			{Name: daemonTrackerTokenVolume, MountPath: "/tracker"},
		},
	}}
}

// daemonTrackerTokenVolumes are the token Secret volume, at the gateway's Secret mode
// and carrying only the token key, and the emptyDir the copy lands in.
func daemonTrackerTokenVolumes(v Values) []Volume {
	mode := bdGatewayTokenSecretMode
	secret := SecretVolumeSource{SecretName: v.DaemonTrackerTokenSecret, DefaultMode: &mode, Items: []KeyToPath{{Key: BdGatewayTokenKey, Path: BdGatewayTokenKey}}}
	return []Volume{{Name: daemonTrackerTokenSecretVolume, Secret: &secret}, {Name: daemonTrackerTokenVolume, EmptyDir: &EmptyDirVolumeSource{Medium: "Memory"}}}
}

// validateDaemonTrackerToken refuses a token Secret with a bad name, no tracker (a
// rehearsal has none), or a tracker URL held back.
func (v Values) validateDaemonTrackerToken() error {
	if v.DaemonTrackerTokenSecret == "" {
		return nil
	}
	if !validDNS1123Subdomain(v.DaemonTrackerTokenSecret) {
		return fmt.Errorf("Values.DaemonTrackerTokenSecret %q: want a Secret name, a DNS-1123 subdomain", v.DaemonTrackerTokenSecret)
	}
	if !v.Tracker {
		return errors.New("Values.DaemonTrackerTokenSecret is set but Values.Tracker is not: the token rides on TRACKER_URL, which renders only with Tracker, and a rehearsal carries no tracker; set Tracker or drop the name")
	}
	if v.NoTrackerURL {
		return errors.New("Values.DaemonTrackerTokenSecret is set with Values.NoTrackerURL: the token rides on TRACKER_URL, which NoTrackerURL holds back; clear NoTrackerURL or drop the name")
	}
	return nil
}

// proxyContainer is one relay: its socat addresses, the CPU share its Values
// field gives it (or the default), and no volume or environment of its own. It is
// a native sidecar, restartPolicy Always, so the kubelet stops it after the
// daemon container.
func proxyContainer(name, image, host string, port int, cpu string) Container {
	return Container{
		Name:  name,
		Image: image,
		Args: []string{
			fmt.Sprintf("TCP-LISTEN:%d,fork,reuseaddr,bind=127.0.0.1", port),
			fmt.Sprintf("TCP:%s:%d", host, port),
		},
		Resources: &ContainerResources{
			Requests: proxyResourceList(cpu),
			Limits:   proxyResourceList(cpu),
		},
		RestartPolicy: "Always",
	}
}

// proxyResourceList is one relay's share; each call builds its own map, so
// requests and limits never share one.
func proxyResourceList(cpu string) map[string]string {
	return map[string]string{"cpu": cpu, "memory": proxyMemory}
}

// daemonContainer is the daemon's container. Its arguments are the live compose
// file's daemon command, so the entrypoint reads the same flags from the same
// fixed paths (manifestdata.LiveOMTokenPath and manifestdata.LiveForgeTokenPath).
//
// It carries no preStop hook: SIGTERM plus the pod's
// terminationGracePeriodSeconds is the drain. A hook would have to run a drain
// command the image does not have; no such daemon subcommand exists, so the
// manifest names none rather than a command that only logs a failure.
func daemonContainer(v Values) Container {
	c := Container{
		Name:       Name,
		Image:      v.Image,
		Args:       daemonArgs(v),
		WorkingDir: TownRootPath,
		Env:        daemonEnvironment(v),
		Resources: &ContainerResources{
			Requests: daemonResourceRequests(v),
			Limits:   resourceList(v),
		},
		VolumeMounts: mounts(v),
		ReadinessProbe: &Probe{
			// gt status --line --ready exits 0 when the report is fresh and every
			// non-green field is recorded (a state the town accepts, such as
			// dispatch off) or an attention row that only asks a person to look
			// (a bead waiting for the overseer, an escalation). A stale report or
			// an unrecorded non-green serving field keeps the pod not Ready, with
			// the reason on stderr (internal/cmd/status_health.go). Plain
			// gt status --line is not used: its exit code is the verdict alone, so
			// an accepted non-green state would hold the pod out of readiness. The
			// image must carry the --ready flag.
			Exec:                &ExecAction{Command: []string{"gt", "status", "--line", "--ready"}},
			InitialDelaySeconds: 30,
			PeriodSeconds:       30,
			TimeoutSeconds:      10,
			FailureThreshold:    3,
		},
		LivenessProbe: &Probe{
			// gt daemon status reports whether the daemon runs, not whether the
			// town is green (internal/cmd/daemon.go: 0 running, 3 not running),
			// so a degraded or red town never restarts the pod: liveness is
			// looser than readiness. Probed 2026-11-08: it exited 3 for a
			// daemon that is not running. The longer period and the higher
			// failure threshold keep one slow read from killing the pod.
			Exec:                &ExecAction{Command: []string{"gt", "daemon", "status"}},
			InitialDelaySeconds: 60,
			PeriodSeconds:       60,
			TimeoutSeconds:      15,
			FailureThreshold:    5,
		},
	}
	if v.Rehearsal {
		// A rehearsal pod has no Dolt, so gt status --line --ready reads
		// dolt=unreachable: a non-green serving field no one records, which
		// holds the pod not Ready for good. A rehearsal can prove its daemon
		// runs, and gt daemon status exits 0 for a running daemon, 3 for one
		// that is not (internal/cmd/daemon.go).
		c.ReadinessProbe = &Probe{
			Exec:                &ExecAction{Command: []string{"gt", "daemon", "status"}},
			InitialDelaySeconds: 30,
			PeriodSeconds:       30,
			TimeoutSeconds:      10,
			FailureThreshold:    3,
		}
	}
	return c
}

// daemonArgs is the container's argument list: the flags the image's entrypoint
// reads credentials from. The live compose render writes the same argv from
// liveDaemonCommand, and TestPodCommandEqualsTheComposeCommand holds the two
// equal.
func daemonArgs(v Values) []string {
	var args []string
	if v.OMToken {
		args = append(args, "--om-token-file", manifestdata.LiveOMTokenPath)
	}
	if v.ForgeHost != "" {
		args = append(args, "--forge-host", v.ForgeHost, "--forge-token-file", manifestdata.LiveForgeTokenPath)
	}
	if v.Rehearsal {
		args = append(args, RehearsalFlag)
	}
	return args
}

// daemonEnvironment is the daemon container's environment: the shared pod
// environment, the daemon's own bd gateway pair and push URL, then the caller's
// names, the cloud directories the render mounts, and last the Ollama endpoint
// its weekly story-points retrain embeds with.
// The dashboard runs no retrain and reads no daemon gateway, so its container takes
// containerEnvironment and its own pair (dashboardContainer).
//
// A pod with no gateway alias carries no endpoint: DoltHostName resolves in the
// pod only through that alias, so a rehearsal, or a live render with no gateway
// address, would point the retrain at a name it cannot look up.
func daemonEnvironment(v Values) []EnvVar {
	env := sharedEnvironment(v)
	// The forwarder reads the daemon's gateway from these two names, so the
	// container names the gateway and the token file only when the render mounts
	// the token. The pair is the daemon's alone: the dashboard mounts its own
	// token Secret and names only its own pair, and a container that carried
	// both would list each name twice, which kubectl refuses.
	if v.DaemonBdGatewayURL != "" {
		env = append(env, BdGatewayEnv(v.DaemonBdGatewayURL)...)
	}
	// The pusher's name is the daemon's alone, for the same reason, and it is set
	// only when the render names the push Service.
	if v.DaemonBdGatewayPushURL != "" {
		env = append(env, BdGatewayPushEnv(v.DaemonBdGatewayPushURL)...)
	}
	env = append(env, callerEnvironment(v)...)
	// The cloud reporters read the directories this render mounts; naming neither
	// mounts nothing, so the cloud step selects the Postgres source.
	if v.CloudReportsHostPath != "" {
		env = append(env, EnvVar{Name: cloudReportsEnv, Value: v.CloudReportsHostPath})
	}
	if v.CloudReleasesHostPath != "" {
		env = append(env, EnvVar{Name: cloudReleasesEnv, Value: v.CloudReleasesHostPath})
	}
	if len(hostAliases(v)) == 0 {
		return env
	}
	return append(env, EnvVar{Name: storypointsEmbedURLEnv, Value: StorypointsEmbedURL})
}

// containerEnvironment is the environment both containers share: the render-owned
// names at the mounted paths, the pod's identity and clock, then every caller
// name the decision table keeps, sorted. The daemon resolves its config directory
// through XDG_CONFIG_HOME, which is where the Secrets are mounted.
//
// It carries no bd gateway pair: the daemon's is daemonEnvironment's and the
// dashboard's is dashboardContainer's, since each names its own token Secret.
//
// Values.Env is the same map the compose writer renders as its daemon service's
// Env. TestPodEnvEqualsTheComposeEnv holds the two services equal but for the
// names composeOnlyEnv drops, and callerEnvironment applies podEnvDecisions
// to the names that stay.
func containerEnvironment(v Values) []EnvVar {
	return append(sharedEnvironment(v), callerEnvironment(v)...)
}

// sharedEnvironment is the part of the pod's environment every container carries:
// the render-owned names at the mounted paths, the pod's identity and clock, and
// the two Service URLs the render derives from Values.
func sharedEnvironment(v Values) []EnvVar {
	env := []EnvVar{
		{Name: TownRootEnv, Value: TownRootPath},
		{Name: ConfigHomeEnv, Value: manifestdata.LiveOpenShellConfigHome},
		{Name: ContainerNameEnv, Value: podEnvDecisions[ContainerNameEnv].value},
		{Name: ContainerModeEnv, Value: podEnvDecisions[ContainerModeEnv].value},
		{Name: timeZoneEnv, Value: podEnvDecisions[timeZoneEnv].value},
	}
	// The forge-reading children default to the pod's own loopback, which is not
	// Forgejo, so a pod given a forge host names the host the git credential
	// helper reads. ForgeHost is validated as host:port before this
	// runs, and a rehearsal given one reads the same Forgejo, so it carries the
	// name in every mode.
	if v.ForgeHost != "" {
		env = append(env, EnvVar{Name: forgejoAPIURLEnv, Value: "http://" + v.ForgeHost + "/api/v1"})
	}
	// NoTrackerURL holds the name back while the tracker renders.
	if v.Tracker && !v.NoTrackerURL {
		env = append(env, EnvVar{Name: TrackerURLEnv, Value: trackerURL()})
		// The token file rides on the URL, in every container that carries it.
		if v.DaemonTrackerTokenSecret != "" {
			env = append(env, EnvVar{Name: TrackerAllowHTTPHostEnv, Value: TrackerName}, EnvVar{Name: TrackerTokenFileEnv, Value: daemonTrackerPath})
		}
	}
	return env
}

// callerEnvironment is the tail of the pod's environment: every caller name the
// decision table keeps, sorted, then HM_CONFIG when the render mounts the derived
// hm config.
func callerEnvironment(v Values) []EnvVar {
	env := []EnvVar{}
	kept := make(map[string]string, len(v.Env)+1)
	for name, value := range v.Env {
		kept[name] = value
	}
	// The live pod always names the backup root it mounts. The daemon falls back
	// to a path that does not exist in the pod when the name is unset, and the
	// town reads backup=none. validateEnv already holds a caller's
	// value to DoltBackupPath, so this overwrites nothing the caller chose.
	if !v.Rehearsal {
		kept[doltBackupRootEnv] = DoltBackupPath
	}
	for _, name := range sortedKeys(kept) {
		if _, dropped := composeOnlyEnv[name]; dropped {
			continue
		}
		env = append(env, EnvVar{Name: name, Value: kept[name]})
	}
	// HM_CONFIG names the derived hm config only when the render mounts it, so the
	// pod never points hm at a path no Secret fills.
	if v.HMConfig {
		env = append(env, EnvVar{Name: hmConfigEnv, Value: HMConfigPath})
	}
	return env
}

// hostAliases is the Dolt name the pod resolves to the host gateway: the live
// pods carry it, and a rehearsal or an unset gateway carries none.
func hostAliases(v Values) []HostAlias {
	if v.HostGatewayIP == "" || v.Rehearsal {
		return nil
	}
	return []HostAlias{{IP: v.HostGatewayIP, Hostnames: []string{DoltHostName}}}
}

// dashboardService publishes the dashboard's port inside the cluster. Its selector
// is the dashboard pod's own label, so the daemon's pods are not published.
func dashboardService(namespace string) Service {
	return Service{
		TypeMeta: TypeMeta{APIVersion: "v1", Kind: "Service"},
		Metadata: ObjectMeta{Name: DashboardName, Namespace: namespace, Labels: dashboardLabels()},
		Spec: ServiceSpec{
			Type:     "ClusterIP",
			Selector: dashboardSelectorLabels(),
			Ports:    []ServicePort{{Name: "http", Port: DashboardPort, Protocol: "TCP"}},
		},
	}
}

// trackerURL is the trackerd Service as the daemon container reaches it: the
// bare Service name and TrackerPort, which resolve because trackerService and
// the daemon Deployment share the render's namespace.
func trackerURL() string {
	return "http://" + TrackerName + ":" + strconv.Itoa(TrackerPort)
}

// trackerService publishes the relay's port inside the cluster, so another pod
// in the control cluster reaches trackerd by name. Its selector is the tracker
// pod's own label, which neither the daemon's nor the dashboard's pods carry.
// The port is the relay's TrackerPort, not trackerd's loopback listen.
func trackerService(namespace string) Service {
	return Service{
		TypeMeta: TypeMeta{APIVersion: "v1", Kind: "Service"},
		Metadata: ObjectMeta{Name: TrackerName, Namespace: namespace, Labels: trackerLabels()},
		Spec: ServiceSpec{
			Type:     "ClusterIP",
			Selector: trackerSelectorLabels(),
			Ports:    []ServicePort{{Name: "http", Port: TrackerPort, Protocol: "TCP"}},
		},
	}
}

// dashboardDeployment is the dashboard's pod: one container running `gt dashboard`,
// the town-state claim read-only, and the viewer token. The pod takes no
// ServiceAccount token, and its only writable volume is an emptyDir at /tmp.
func dashboardDeployment(v Values, namespace string) (Deployment, error) {
	vols, err := dashboardVolumes(v)
	if err != nil {
		return Deployment{}, err
	}
	automount := false
	return Deployment{
		TypeMeta: TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		Metadata: ObjectMeta{Name: DashboardName, Namespace: namespace, Labels: dashboardLabels()},
		Spec: DeploymentSpec{
			Replicas: 1,
			Strategy: DeploymentStrategy{Type: "Recreate"},
			Selector: LabelSelector{MatchLabels: dashboardSelectorLabels()},
			Template: PodTemplate{
				Metadata: PodTemplateMeta{Labels: dashboardLabels()},
				Spec: PodSpec{
					AutomountServiceAccountToken: &automount,
					HostAliases:                  hostAliases(v),
					InitContainers:               daemonTrackerInits(v),
					Containers:                   []Container{dashboardContainer(v)},
					Volumes:                      vols,
				},
			},
		},
	}, nil
}

// dashboardContainer runs `gt dashboard` on loopback: the command replaces the
// image's entrypoint, which is the daemon's, and no --bind is passed, so the page
// listens on 127.0.0.1 where a port-forward reaches it. Its environment is the
// shared pod environment, so GT_DAEMON_SUPERVISOR resolves Dolt to the container
// host here as it does in the daemon; it carries no STORYPOINTS_EMBED_URL, which
// only the daemon's retrain reads (daemonEnvironment). Set, Values.BdGatewayURL
// adds the dashboard's own gateway pair after that list, and Values.BdGatewayPushURL
// adds BD_GATEWAY_PUSH_URL; the daemon's pair is never carried here, since the
// dashboard mounts no daemon token, but the tracker token copy is mounted when set.
//
// Its probes are curl on the index. The index is static HTML that reads no Dolt
// (internal/dashboard/server.go), so a Dolt outage on the Mac does not restart the
// pod.
func dashboardContainer(v Values) Container {
	env := containerEnvironment(v)
	// The gateway names are the dashboard's own, added after the shared environment,
	// so with the URL unset the container carries no gateway pair at all.
	if v.BdGatewayURL != "" {
		env = append(env, BdGatewayEnv(v.BdGatewayURL)...)
	}
	// The pusher's name is the dashboard's own, added only when the render names
	// the push Service.
	if v.BdGatewayPushURL != "" {
		env = append(env, BdGatewayPushEnv(v.BdGatewayPushURL)...)
	}
	return Container{
		Name:           DashboardName,
		Image:          v.Image,
		Command:        []string{"gt"},
		Args:           []string{"dashboard", "--port", strconv.Itoa(DashboardPort)},
		WorkingDir:     TownRootPath,
		Env:            env,
		VolumeMounts:   dashboardMounts(v),
		Resources:      dashboardResources(v),
		ReadinessProbe: dashboardProbe(20, 15, 10, 3),
		// Liveness is no stricter than readiness: every number is at least the
		// readiness number, and the longer delay and threshold keep one slow read
		// from restarting the pod.
		LivenessProbe: dashboardProbe(60, 60, 15, 5),
	}
}

// dashboardProbe is an exec of curl -fsS on the index. -f makes an error status
// exit non-zero, and a refused connection exits non-zero too, so both keep the pod
// not Ready.
func dashboardProbe(initialDelay, period, timeout, failures int32) *Probe {
	return &Probe{
		Exec: &ExecAction{Command: []string{
			"curl", "-fsS", "-o", "/dev/null", "http://127.0.0.1:" + strconv.Itoa(DashboardPort) + "/",
		}},
		InitialDelaySeconds: initialDelay,
		PeriodSeconds:       period,
		TimeoutSeconds:      timeout,
		FailureThreshold:    failures,
	}
}

const ledgerReaderFile = "ledger-reader.dsn"
const dashboardLedgerReaderPath = manifestdata.LiveConfigDirPath + "/" + ledgerReaderFile

// dashboardMounts are the dashboard's paths: the town state read-only, the viewer
// token as one read-only file where the page reads it, the /tmp emptyDir, the om
// config read-only when Values.OMToken is set, and the gateway token directory
// read-only when Values.BdGatewayURL is set. The ledger reader's DSN is read-only
// when Values.Secrets lists it, and it is SELECT-only.
func dashboardMounts(v Values) []VolumeMount {
	m := []VolumeMount{
		{Name: TownStateClaim, MountPath: TownRootPath, ReadOnly: true},
		{Name: secretVolumeName(ViewerTokenFile), MountPath: dashboardViewerPath, SubPath: ViewerTokenFile, ReadOnly: true},
		{Name: DashboardTmpVolume, MountPath: DashboardTmpPath},
	}
	if _, ok := v.secretEntry(ledgerReaderFile); ok {
		m = append(m, VolumeMount{Name: secretVolumeName(ledgerReaderFile), MountPath: dashboardLedgerReaderPath, SubPath: ledgerReaderFile, ReadOnly: true})
	}
	if v.OMToken {
		// The om config is read from the town-state volume beside the daemon's, at the
		// same subPath; the token itself is not mounted.
		m = append(m, VolumeMount{
			Name:      TownStateClaim,
			MountPath: manifestdata.LiveOMConfigPath,
			SubPath:   OMConfigSubPath,
			ReadOnly:  true,
		})
	}
	if v.BdGatewayURL != "" {
		m = append(m, BdGatewayMount())
	}
	if v.DaemonTrackerTokenSecret != "" {
		m = append(m, VolumeMount{Name: daemonTrackerTokenVolume, MountPath: daemonTrackerDir, ReadOnly: true})
	}
	return m
}

// dashboardVolumes are the dashboard's volumes: the town-state claim, the /tmp
// emptyDir, the viewer Secret at the entry's manifest mode, the ledger reader's DSN
// Secret when Values.Secrets lists it, and the gateway's read-class token Secret when
// Values.BdGatewayURL is set. The DSN is SELECT-only, so no write-capable Secret is held.
func dashboardVolumes(v Values) ([]Volume, error) {
	viewer, ok := v.viewerEntry()
	if !ok {
		return nil, fmt.Errorf("Values.Secrets holds no %s entry the dashboard can mount", ViewerTokenFile)
	}
	token, err := secretVolume(viewer)
	if err != nil {
		return nil, fmt.Errorf("Values.Secrets %q: %w", viewer.Name, err)
	}
	vols := []Volume{
		{Name: TownStateClaim, PersistentVolumeClaim: &PVCVolumeSource{ClaimName: TownStateClaim}},
		{Name: DashboardTmpVolume, EmptyDir: &EmptyDirVolumeSource{}},
		token,
	}
	if reader, ok := v.secretEntry(ledgerReaderFile); ok {
		vol, err := secretVolume(reader)
		if err != nil {
			return nil, fmt.Errorf("Values.Secrets %q: %w", reader.Name, err)
		}
		vols = append(vols, vol)
	}
	if v.BdGatewayURL != "" {
		vols = append(vols, BdGatewayVolume(BdGatewayDashboardSecretName))
	}
	if v.DaemonTrackerTokenSecret != "" {
		vols = append(vols, daemonTrackerTokenVolumes(v)...)
	}
	return vols, nil
}

// dashboardSelectorLabels are what the dashboard's Deployment and Service select
// its pods by: its own name, which the daemon's pods do not carry.
func dashboardSelectorLabels() map[string]string {
	return map[string]string{"app.kubernetes.io/name": DashboardName}
}

// dashboardLabels are the labels on every dashboard object and its pod.
func dashboardLabels() map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":       DashboardName,
		"app.kubernetes.io/managed-by": "gt",
	}
}

// resourceList is the container's CPU and memory share.
func resourceList(v Values) map[string]string {
	return map[string]string{"cpu": v.CPU, "memory": v.Memory}
}

// daemonResourceRequests is the daemon container's requests: Values.CPURequest
// when it is set, with Values.Memory, and otherwise the same pair as the limits.
func daemonResourceRequests(v Values) map[string]string {
	if v.CPURequest == "" {
		return resourceList(v)
	}
	return map[string]string{"cpu": v.CPURequest, "memory": v.Memory}
}

// trackerDeployment is the tracker's pod: trackerd on loopback, with the DSN
// Secret's dsn key in TRACKER_DSN, and a socat sidecar publishing it. The pod
// takes no ServiceAccount token and mounts no volume, so it reaches nothing on
// the Mac and nothing in the town.
//
// Its strategy is RollingUpdate with maxUnavailable 0 and maxSurge 1, as the
// gateway's is: the new tracker starts, and passes its readiness, before the old one
// stops, so a roll leaves no gap in tracker service. Two tracker pods are safe for
// the length of a roll: the pod mounts no volume and binds no host port, its state is
// in Postgres, migrations run under an advisory lock, and the reaper's passes repeat
// safely. Replicas stays 1 in steady state.
func trackerDeployment(v Values, namespace string) Deployment {
	automount := false
	maxUnavailable := int32(0)
	maxSurge := int32(1)
	return Deployment{
		TypeMeta: TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		Metadata: ObjectMeta{Name: TrackerName, Namespace: namespace, Labels: trackerLabels()},
		Spec: DeploymentSpec{
			Replicas: 1,
			Strategy: DeploymentStrategy{
				Type:          "RollingUpdate",
				RollingUpdate: &RollingUpdateStrategy{MaxUnavailable: &maxUnavailable, MaxSurge: &maxSurge},
			},
			Selector: LabelSelector{MatchLabels: trackerSelectorLabels()},
			Template: PodTemplate{
				Metadata: PodTemplateMeta{Labels: trackerLabels()},
				Spec: PodSpec{
					AutomountServiceAccountToken: &automount,
					// The relay is a native sidecar, so the kubelet stops it after
					// trackerd has exited.
					InitContainers: []Container{trackerRelayContainer(v)},
					Containers:     []Container{trackerContainer(v)},
				},
			},
		},
	}
}

// trackerContainer runs trackerd on its loopback port. trackerd refuses any other
// listen, so the relay is the only way another pod reaches it. Its resources are
// its own small pair (trackerResourceRequests and trackerResourceLimits), not the
// daemon's Values.CPU and Values.Memory, which are sized for the whole town.
func trackerContainer(v Values) Container {
	return Container{
		Name:    TrackerName,
		Image:   v.Image,
		Command: []string{"trackerd"},
		Args:    []string{"-listen", "127.0.0.1:" + strconv.Itoa(TrackerListenPort)},
		Env: []EnvVar{{
			Name: TrackerDSNEnv,
			ValueFrom: &EnvVarSource{SecretKeyRef: &SecretKeySelector{
				Name: v.TrackerDSNSecret,
				Key:  TrackerDSNKey,
			}},
		}},
		Resources: &ContainerResources{
			Requests: trackerResourceRequests(),
			Limits:   trackerResourceLimits(),
		},
		ReadinessProbe: trackerProbe(20, 15, 10, 3),
		// Liveness is no stricter than readiness: every number is at least the
		// readiness number, and the longer delay and threshold keep one slow
		// request from restarting the pod.
		LivenessProbe: trackerProbe(60, 60, 15, 5),
	}
}

// trackerProbe runs curl in the trackerd container through the relay's port, so
// one probe covers trackerd and the relay together. It passes when trackerd
// answered an HTTP request, a 401 included, since that is what trackerd sends
// to an unauthenticated request (tracker/server/server.go); -f is absent because
// it would fail the probe for ever. Relay down is connection refused; relay up
// with trackerd down is an empty reply (curl exit 52, reasoned from socat
// closing an accepted connection whose upstream refused, not measured); a hang
// hits --max-time. It does not check that the token store or Postgres work: a
// 401 needs neither.
func trackerProbe(initialDelay, period, timeout, failures int32) *Probe {
	return &Probe{
		Exec: &ExecAction{Command: []string{
			"curl", "-sS", "-o", "/dev/null", "--max-time", "5",
			"http://127.0.0.1:" + strconv.Itoa(TrackerPort) + "/v1/stats",
		}},
		InitialDelaySeconds: initialDelay,
		PeriodSeconds:       period,
		TimeoutSeconds:      timeout,
		FailureThreshold:    failures,
	}
}

// trackerRelayContainer publishes trackerd for the rest of the cluster: it
// listens on every interface on TrackerPort, unlike the proxy sidecars, which
// bind 127.0.0.1 because they reach outward rather than being reached.
func trackerRelayContainer(v Values) Container {
	return Container{
		Name:  TrackerRelayContainer,
		Image: v.ProxyImage,
		Args: []string{
			fmt.Sprintf("TCP-LISTEN:%d,fork,reuseaddr", TrackerPort),
			fmt.Sprintf("TCP:127.0.0.1:%d", TrackerListenPort),
		},
		Resources: &ContainerResources{
			Requests: proxyResourceList(proxyCPU),
			Limits:   proxyResourceList(proxyCPU),
		},
		RestartPolicy: "Always",
	}
}

// trackerSelectorLabels are what the tracker's Deployment selects its pods by:
// its own name, which the daemon's and dashboard's pods do not carry.
func trackerSelectorLabels() map[string]string {
	return map[string]string{"app.kubernetes.io/name": TrackerName}
}

// trackerLabels are the labels on the tracker Deployment and its pod.
func trackerLabels() map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":       TrackerName,
		"app.kubernetes.io/managed-by": "gt",
	}
}

// trackerBackupCronJob renders the nightly tracker dump: an init container copies
// trackerbackup out of the daemon image into an emptyDir, and the main container
// runs it in the postgres image, so the dump uses that image's pg_dump. The dump
// lands on the tracker-backup claim or the host directory
// Values.TrackerBackupHostPath names, the only volume besides that emptyDir.
//
// The pod takes no ServiceAccount token and mounts no host path unless
// Values.TrackerBackupHostPath names one. ConcurrencyPolicy Forbid and the Job's
// deadline stop two dumps overlapping and end a hung pg_dump. The postgres image
// runs as root and reads the dump volume as root, so it sets no runAsNonRoot. The
// DSN reaches trackerbackup only through the Secret's dsn key, in an environment
// variable, never in an argument.
func trackerBackupCronJob(v Values, namespace string) CronJob {
	automount := false
	return CronJob{
		TypeMeta: TypeMeta{APIVersion: "batch/v1", Kind: "CronJob"},
		Metadata: ObjectMeta{Name: TrackerBackupName, Namespace: namespace, Labels: trackerBackupLabels()},
		Spec: CronJobSpec{
			Schedule:                   v.TrackerBackupSchedule,
			ConcurrencyPolicy:          trackerBackupConcurrency,
			SuccessfulJobsHistoryLimit: trackerBackupSuccessfulHistory,
			FailedJobsHistoryLimit:     trackerBackupFailedHistory,
			JobTemplate: JobTemplate{Spec: JobSpec{
				BackoffLimit:          trackerBackupBackoffLimit,
				ActiveDeadlineSeconds: trackerBackupDeadlineSeconds,
				Template: PodTemplate{
					Metadata: PodTemplateMeta{Labels: trackerBackupLabels()},
					Spec: PodSpec{
						AutomountServiceAccountToken: &automount,
						RestartPolicy:                "Never",
						InitContainers:               []Container{trackerBackupCopy(v)},
						Containers:                   []Container{trackerBackupDump(v)},
						Volumes: []Volume{
							trackerBackupVolume(v),
							{Name: TrackerBackupBinVolume, EmptyDir: &EmptyDirVolumeSource{}},
						},
					},
				},
			}},
		},
	}
}

// trackerBackupVolume is the volume the dumps land on: the host directory
// Values.TrackerBackupHostPath names, when it is set, else the tracker-backup
// claim. Either way it keeps the claim's name.
func trackerBackupVolume(v Values) Volume {
	if v.TrackerBackupHostPath != "" {
		return Volume{Name: TrackerBackupClaim, HostPath: &HostPathVolumeSource{Path: v.TrackerBackupHostPath, Type: hostPathDirectory}}
	}
	return Volume{Name: TrackerBackupClaim, PersistentVolumeClaim: &PVCVolumeSource{ClaimName: TrackerBackupClaim}}
}

// trackerBackupCopy is the init container that copies trackerbackup from the daemon
// image into the emptyDir. cp -p keeps the binary's 0755 mode, so the main container
// can run it whatever the image's umask.
func trackerBackupCopy(v Values) Container {
	return Container{
		Name:         TrackerBackupCopyContainer,
		Image:        v.Image,
		Command:      []string{"cp", "-p", trackerBackupSource, trackerBackupBinary},
		Resources:    &ContainerResources{Requests: map[string]string{"cpu": "100m", "memory": "128Mi"}},
		VolumeMounts: []VolumeMount{{Name: TrackerBackupBinVolume, MountPath: TrackerBackupBinPath}},
	}
}

// trackerBackupDump is the main container: trackerbackup in the postgres image, so
// it runs that image's pg_dump. Command replaces the postgres entrypoint, so the
// image's database is never initialized. The binary is read from the emptyDir, which
// this container mounts read-only.
func trackerBackupDump(v Values) Container {
	return Container{
		Name:    TrackerBackupDumpContainer,
		Image:   v.TrackerBackupImage,
		Command: []string{trackerBackupBinary},
		Args: []string{
			"-dir", TrackerBackupPath,
			"-keep", strconv.Itoa(TrackerBackupKeep),
			"-pg-bin", TrackerBackupPgBin,
		},
		Env: []EnvVar{{
			Name: TrackerDSNEnv,
			ValueFrom: &EnvVarSource{SecretKeyRef: &SecretKeySelector{
				Name: v.TrackerDSNSecret,
				Key:  TrackerDSNKey,
			}},
		}},
		Resources: &ContainerResources{Requests: map[string]string{"cpu": "100m", "memory": "128Mi"}},
		VolumeMounts: []VolumeMount{
			{Name: TrackerBackupClaim, MountPath: TrackerBackupPath},
			{Name: TrackerBackupBinVolume, MountPath: TrackerBackupBinPath, ReadOnly: true},
		},
	}
}

// trackerBackupLabels are the labels on the dump CronJob and its pods. They name the
// dump, not the daemon, so the daemon's selector never matches them.
func trackerBackupLabels() map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":       TrackerBackupName,
		"app.kubernetes.io/managed-by": "gt",
	}
}

// volumes are the claims at the container's paths, the scratch emptyDir, and
// one volume per rendered Secret. A Secret volume is named after its file with
// the dots of a file name replaced, since a volume name is a DNS-1123 label.
// Each Secret volume's defaultMode is the entry's manifest mode, so the file the
// pod reads carries the permission the manifest allows (gt-nlf1i6: the cloud
// ledger reader refuses a DSN file readable by group or others). Those files are
// root-owned, so a USER in the daemon image would leave the daemon unable to read
// them; TestSecretVolumesFitTheImageUser holds each volume to the image's user.
func volumes(v Values) ([]Volume, error) {
	vols := []Volume{
		{Name: TownStateClaim, PersistentVolumeClaim: &PVCVolumeSource{ClaimName: TownStateClaim}},
	}
	// A rehearsal carries no landing work root, so it cannot write the live
	// landing work.
	if !v.Rehearsal {
		vols = append(vols, Volume{Name: LandingWorkClaim, PersistentVolumeClaim: &PVCVolumeSource{ClaimName: LandingWorkClaim}})
	}
	vols = append(vols,
		doltBackupVolume(v),
		Volume{Name: TempVolume, EmptyDir: &EmptyDirVolumeSource{}},
	)
	// The town-state archives are the host's, so the pod mounts the host
	// directory read-write when Values names one.
	if v.TownStateBackupHostPath != "" {
		vols = append(vols, townStateBackupVolume(v))
	}
	// The type is Directory, so a directory the operator has not created fails
	// the pod rather than being created on the host.
	if v.CloudReportsHostPath != "" {
		vols = append(vols, Volume{Name: CloudReportsVolume, HostPath: &HostPathVolumeSource{Path: v.CloudReportsHostPath, Type: hostPathDirectory}})
	}
	if v.CloudReleasesHostPath != "" {
		vols = append(vols, Volume{Name: CloudReleasesVolume, HostPath: &HostPathVolumeSource{Path: v.CloudReleasesHostPath, Type: hostPathDirectory}})
	}
	for i, file := range v.Secrets {
		vol, err := secretVolume(file)
		if err != nil {
			return nil, fmt.Errorf("Values.Secrets[%d] %q: %w", i, file.Name, err)
		}
		vols = append(vols, vol)
	}
	if v.PolecatImage != "" {
		vols = append(vols, polecatImageVolume())
	}
	if !v.Rehearsal {
		vols = append(vols, openShellVolume())
	}
	if v.CloudCheckKey {
		// KeyToPath keeps the key.json name: the Secret's key is the file name
		// the operator created, and the mount is a subPath of it.
		mode := int32(0o400)
		vols = append(vols, Volume{
			Name: CloudCheckKeySecretName,
			Secret: &SecretVolumeSource{
				SecretName:  CloudCheckKeySecretName,
				DefaultMode: &mode,
				Items:       []KeyToPath{{Key: CloudCheckKeyKey, Path: CloudCheckKeyKey}},
			},
		})
	}
	if v.DeepSeekBalanceKey {
		mode := int32(0o400)
		vols = append(vols, Volume{
			Name: DeepSeekBalanceSecretName,
			Secret: &SecretVolumeSource{
				SecretName:  DeepSeekBalanceSecretName,
				DefaultMode: &mode,
				Items:       []KeyToPath{{Key: DeepSeekBalanceKey, Path: DeepSeekBalanceKey}},
			},
		})
	}
	if v.SMTPPassword {
		mode := int32(0o400)
		vols = append(vols, Volume{
			Name: SMTPSecretName,
			Secret: &SecretVolumeSource{
				SecretName:  SMTPSecretName,
				DefaultMode: &mode,
				Items:       []KeyToPath{{Key: SMTPSecretKey, Path: SMTPSecretKey}},
			},
		})
	}
	if v.HMConfig {
		mode := int32(0o400)
		vols = append(vols, Volume{
			Name: HMConfigSecretName,
			Secret: &SecretVolumeSource{
				SecretName:  HMConfigSecretName,
				DefaultMode: &mode,
				Items:       []KeyToPath{{Key: HMConfigKey, Path: HMConfigKey}},
			},
		})
	}
	if v.DaemonBdGatewayURL != "" {
		vols = append(vols, BdGatewayVolume(BdGatewayDaemonSecretName))
	}
	if v.DaemonTrackerTokenSecret != "" {
		vols = append(vols, daemonTrackerTokenVolumes(v)...)
	}
	return vols, nil
}

// doltBackupVolume is the volume the pod mounts at DoltBackupPath: the host
// directory Values.DoltBackupHostPath names, when it is set, else the dolt-backup
// claim. The volume keeps the claim's name, so the mount names the same volume
// either way.
func doltBackupVolume(v Values) Volume {
	if v.DoltBackupHostPath != "" {
		return Volume{Name: DoltBackupClaim, HostPath: &HostPathVolumeSource{Path: v.DoltBackupHostPath, Type: hostPathDirectory}}
	}
	return Volume{Name: DoltBackupClaim, PersistentVolumeClaim: &PVCVolumeSource{ClaimName: DoltBackupClaim}}
}

// townStateBackupVolume is the hostPath volume that carries the host's
// town-state backups. The type is Directory, so a host directory the operator
// has not created fails the pod rather than being created on the host.
func townStateBackupVolume(v Values) Volume {
	return Volume{Name: TownStateBackupVolume, HostPath: &HostPathVolumeSource{Path: v.TownStateBackupHostPath, Type: hostPathDirectory}}
}

// secretVolume is the pod volume that carries file's Secret, at the entry's
// manifest mode.
func secretVolume(file manifestdata.SecretFile) (Volume, error) {
	mode, err := secretFileMode(file)
	if err != nil {
		return Volume{}, err
	}
	return Volume{
		Name:   secretVolumeName(file.Name),
		Secret: &SecretVolumeSource{SecretName: SecretNamePrefix + file.Name, DefaultMode: &mode},
	}, nil
}

// polecatImageVolume projects the pod template's polecat-image annotation to the
// file PolecatImageFile. The file is mode 0444 and its mount is read-only (see
// mounts), so the pod's own processes have no write path to it.
func polecatImageVolume() Volume {
	mode := int32(0o444)
	return Volume{
		Name: PolecatImageVolume,
		DownwardAPI: &DownwardAPIVolumeSource{
			DefaultMode: &mode,
			Items: []DownwardAPIVolumeFile{{
				Path:     PolecatImageFile,
				FieldRef: &ObjectFieldSelector{FieldPath: "metadata.annotations['" + PolecatImageAnnotation + "']"},
			}},
		},
	}
}

// secretFileMode is an entry's manifest mode as the octal permission bits its
// Secret volume's defaultMode takes. The manifest's form is four octal digits
// with no group or other bits (manifestdata.ValidateSecretsManifest), and the
// renderer re-checks it because Values is a caller's value.
func secretFileMode(file manifestdata.SecretFile) (int32, error) {
	bits, err := strconv.ParseUint(file.Mode, 8, 32)
	if err != nil || len(file.Mode) != 4 || file.Mode[0] != '0' || bits&0o077 != 0 {
		return 0, fmt.Errorf("mode %q is not a four-digit octal mode with no group or other bits, such as 0600", file.Mode)
	}
	return int32(bits), nil //nolint:gosec // the four-digit form with no group or other bits caps bits at 0o700, far inside int32
}

// mounts place each volume at the path the container uses. Each config file is
// a subPath mount of its Secret's one key, at the XDG config directory the
// daemon resolves its token files through; the two credential files are also
// mounted at the fixed paths the command line names.
func mounts(v Values) []VolumeMount {
	m := []VolumeMount{
		{Name: TownStateClaim, MountPath: TownRootPath},
	}
	if !v.Rehearsal {
		m = append(m, VolumeMount{Name: LandingWorkClaim, MountPath: LandingWorkPath})
	}
	m = append(m,
		// A rehearsal must not write a backup of the live Dolt, so its claim is
		// read-only there.
		VolumeMount{Name: DoltBackupClaim, MountPath: DoltBackupPath, ReadOnly: v.Rehearsal},
		VolumeMount{Name: TempVolume, MountPath: TempPath},
	)
	// The mount path is the host path itself, so what the pod writes there lands
	// in the host directory. A rehearsal reads the archives and never writes
	// them, as its dolt-backup claim is read-only.
	if v.TownStateBackupHostPath != "" {
		m = append(m, VolumeMount{Name: TownStateBackupVolume, MountPath: v.TownStateBackupHostPath, ReadOnly: v.Rehearsal})
	}
	// The mount path is the host path itself, read-only in every render.
	if v.CloudReportsHostPath != "" {
		m = append(m, VolumeMount{Name: CloudReportsVolume, MountPath: v.CloudReportsHostPath, ReadOnly: true})
	}
	if v.CloudReleasesHostPath != "" {
		m = append(m, VolumeMount{Name: CloudReleasesVolume, MountPath: v.CloudReleasesHostPath, ReadOnly: true})
	}
	for _, file := range v.Secrets {
		m = append(m, VolumeMount{
			Name:      secretVolumeName(file.Name),
			MountPath: manifestdata.LiveConfigDirPath + "/" + file.Name,
			SubPath:   file.Name,
			ReadOnly:  true,
		})
	}
	if v.OMToken {
		m = append(m, VolumeMount{
			Name:      secretVolumeName(OMTokenFile),
			MountPath: manifestdata.LiveOMTokenPath,
			SubPath:   OMTokenFile,
			ReadOnly:  true,
		})
	}
	if v.ForgeHost != "" {
		m = append(m, VolumeMount{
			Name:      secretVolumeName(v.forgeTokenFile()),
			MountPath: manifestdata.LiveForgeTokenPath,
			SubPath:   v.forgeTokenFile(),
			ReadOnly:  true,
		})
	}
	if v.PolecatImage != "" {
		m = append(m, VolumeMount{
			Name:      PolecatImageVolume,
			MountPath: PolecatImagePath,
			SubPath:   PolecatImageFile,
			ReadOnly:  true,
		})
	}
	if !v.Rehearsal {
		m = append(m, openShellMount())
	}
	if v.CloudCheckKey {
		m = append(m, VolumeMount{
			Name:      CloudCheckKeySecretName,
			MountPath: CloudCheckKeyPath,
			SubPath:   CloudCheckKeyKey,
			ReadOnly:  true,
		})
	}
	if v.DeepSeekBalanceKey {
		m = append(m, VolumeMount{
			Name:      DeepSeekBalanceSecretName,
			MountPath: DeepSeekBalancePath,
			SubPath:   DeepSeekBalanceKey,
			ReadOnly:  true,
		})
	}
	if v.SMTPPassword {
		m = append(m, VolumeMount{
			Name:      SMTPSecretName,
			MountPath: SMTPSecretPath,
			SubPath:   SMTPSecretKey,
			ReadOnly:  true,
		})
	}
	if v.HMConfig {
		m = append(m, VolumeMount{
			Name:      HMConfigSecretName,
			MountPath: HMConfigPath,
			SubPath:   HMConfigKey,
			ReadOnly:  true,
		})
	}
	if v.OMToken {
		// The om config names the token's container path, so it is mounted beside
		// the token. It is read from the town-state volume, whose .runtime/container
		// row is Private and keeps the file's mode.
		m = append(m, VolumeMount{
			Name:      TownStateClaim,
			MountPath: manifestdata.LiveOMConfigPath,
			SubPath:   OMConfigSubPath,
			ReadOnly:  true,
		})
	}
	if v.DaemonBdGatewayURL != "" {
		m = append(m, BdGatewayMount())
	}
	if v.DaemonTrackerTokenSecret != "" {
		m = append(m, VolumeMount{Name: daemonTrackerTokenVolume, MountPath: daemonTrackerDir, ReadOnly: true})
	}
	return m
}

// forgeTokenFile is the Secret entry the pod mounts at the forge token path: the
// landing bot's token in the live pod, the read-only viewer's in a rehearsal.
func (v Values) forgeTokenFile() string {
	if v.Rehearsal {
		return RehearsalForgeTokenFile
	}
	return ForgeTokenFile
}

// secretVolumeName is the pod volume for a Secret of file: a DNS-1123 label.
// The render refuses two files whose volumes collide.
func secretVolumeName(file string) string {
	return strings.ReplaceAll(SecretNamePrefix+file, ".", "-")
}

// selectorLabels are what the Deployment selects its pods by: the name alone.
func selectorLabels() map[string]string {
	return map[string]string{"app.kubernetes.io/name": Name}
}

// sortedKeys returns m's keys in order, so the rendered environment does not
// depend on map iteration.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// objectMeta is the metadata every namespaced object carries. Each call builds
// its own label map, so editing one object's labels leaves the others alone.
func objectMeta(name, namespace string) ObjectMeta {
	return ObjectMeta{Name: name, Namespace: namespace, Labels: labels()}
}

// labels are on every object.
func labels() map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":       Name,
		"app.kubernetes.io/managed-by": "gt",
	}
}

func (v Values) withDefaults() Values {
	if v.TownStateStorage == "" {
		v.TownStateStorage = DefaultTownStateStorage
	}
	if v.LandingWorkStorage == "" {
		v.LandingWorkStorage = DefaultLandingWorkStorage
	}
	if v.DoltBackupStorage == "" {
		v.DoltBackupStorage = DefaultDoltBackupStorage
	}
	if v.TrackerBackupStorage == "" {
		v.TrackerBackupStorage = DefaultTrackerBackupStorage
	}
	if v.TrackerBackupSchedule == "" {
		v.TrackerBackupSchedule = DefaultTrackerBackupSchedule
	}
	if v.StorageClass == "" {
		v.StorageClass = DefaultStorageClass
	}
	if v.ForgejoService == "" && v.ForgejoNamespace == "" {
		v.ForgejoService = DefaultForgejoService
		v.ForgejoNamespace = DefaultForgejoNamespace
	}
	if v.TerminationGraceSeconds == 0 {
		v.TerminationGraceSeconds = DefaultTerminationGraceSeconds
	}
	if v.GatewayProxyCPU == "" {
		v.GatewayProxyCPU = defaultGatewayProxyCPU
	}
	if v.RegistryProxyCPU == "" {
		v.RegistryProxyCPU = defaultRegistryProxyCPU
	}
	// A rehearsal runs beside the live pod and mounts no live credential
	// (validateRehearsal), so its cloud check key, DeepSeek balance key and SMTP
	// password are never mounted.
	if v.Rehearsal {
		v.CloudCheckKey = false
		v.DeepSeekBalanceKey = false
		v.SMTPPassword = false
	}
	return v
}

func (v Values) validate() error {
	if v.Rehearsal {
		if err := v.validateRehearsal(); err != nil {
			return err
		}
	}
	if v.HMConfig && v.Rehearsal {
		return errors.New("Values.HMConfig is for a live render: a rehearsal mounts no derived hm config, so drop one of them")
	}
	if v.Namespace != "" && !validDNS1123Label(v.Namespace) {
		return fmt.Errorf("Values.Namespace %q: want a DNS-1123 label of at most 63 characters, such as gt", v.Namespace)
	}
	if !storageRE.MatchString(v.TownStateStorage) {
		return fmt.Errorf("Values.TownStateStorage %q: want a non-zero whole number and one of Ki, Mi, Gi or Ti, such as 20Gi", v.TownStateStorage)
	}
	if !storageRE.MatchString(v.LandingWorkStorage) {
		return fmt.Errorf("Values.LandingWorkStorage %q: want a non-zero whole number and one of Ki, Mi, Gi or Ti, such as 20Gi", v.LandingWorkStorage)
	}
	if !storageRE.MatchString(v.DoltBackupStorage) {
		return fmt.Errorf("Values.DoltBackupStorage %q: want a non-zero whole number and one of Ki, Mi, Gi or Ti, such as 20Gi", v.DoltBackupStorage)
	}
	if !validDNS1123Subdomain(v.StorageClass) {
		return fmt.Errorf("Values.StorageClass %q: want a DNS-1123 subdomain of at most 253 characters, such as local-path", v.StorageClass)
	}
	switch {
	case v.ForgejoService == "":
		return errors.New("Values.ForgejoService is empty: name the Forgejo Service in the control cluster, or leave both Forgejo fields empty for the default pair")
	case v.ForgejoNamespace == "":
		return errors.New("Values.ForgejoNamespace is empty: name the namespace of the Forgejo Service in the control cluster, or leave both Forgejo fields empty for the default pair")
	case !validDNS1123Label(v.ForgejoService):
		return fmt.Errorf("Values.ForgejoService %q: want a DNS-1123 label of at most 63 characters, such as forgejo", v.ForgejoService)
	case !validDNS1123Label(v.ForgejoNamespace):
		return fmt.Errorf("Values.ForgejoNamespace %q: want a DNS-1123 label of at most 63 characters, such as forgejo", v.ForgejoNamespace)
	}
	if err := v.validateDoltBackupHostPath(); err != nil {
		return err
	}
	if err := v.validateTownStateBackupHostPath(); err != nil {
		return err
	}
	if err := v.validateCloudInputHostPaths(); err != nil {
		return err
	}
	if err := v.validateSecrets(); err != nil {
		return err
	}
	if err := v.validateDashboard(); err != nil {
		return err
	}
	if err := v.validateDashboardCPURequest(); err != nil {
		return err
	}
	if err := v.validateDashboardMemoryRequest(); err != nil {
		return err
	}
	if err := v.validateBdGateway(); err != nil {
		return err
	}
	if err := v.validateDaemonBdGateway(); err != nil {
		return err
	}
	if err := v.validateBdGatewayWorkload(); err != nil {
		return err
	}
	if err := v.validateBdGatewayTrackerToken(); err != nil {
		return err
	}
	if err := v.validateDaemonTrackerToken(); err != nil {
		return err
	}
	if err := v.validateBdGatewayReplicas(); err != nil {
		return err
	}
	if err := v.validateBdGatewayCPURequest(); err != nil {
		return err
	}
	if err := v.validateBdGatewayGoMemLimit(); err != nil {
		return err
	}
	if err := v.validateBdGatewayChildMemoryLimit(); err != nil {
		return err
	}
	if err := v.validateBdGatewayMemory(); err != nil {
		return err
	}
	if err := v.validateTracker(); err != nil {
		return err
	}
	if err := v.validateTrackerBackup(); err != nil {
		return err
	}
	return v.validateDaemon()
}

// validateDashboard refuses the dashboard values the pair cannot render. The
// viewer token is the dashboard's only credential, so its Secret entry must be
// in Secrets: a pod that mounts a Secret that does not exist stays in
// ContainerCreating.
func (v Values) validateDashboard() error {
	if !v.Dashboard {
		return nil
	}
	if v.Rehearsal {
		return errors.New("Values.Dashboard is set with Values.Rehearsal: the dashboard is a live-pod piece, and a rehearsal has its own claim")
	}
	if _, ok := v.viewerEntry(); !ok {
		return fmt.Errorf("Values.Dashboard is set but Values.Secrets holds no %s entry: the dashboard reads its Forgejo token from that Secret, and a pod that mounts a missing Secret stays in ContainerCreating", ViewerTokenFile)
	}
	return nil
}

// validateDashboardCPURequest refuses a CPU request cpuRE does not read: whole cores or
// millicores, positive. Empty is no request. It runs with or without Dashboard, as
// validateBdGatewayCPURequest does, so a value is refused rather than ignored.
func (v Values) validateDashboardCPURequest() error {
	if v.DashboardCPURequest == "" || cpuRE.MatchString(v.DashboardCPURequest) {
		return nil
	}
	return fmt.Errorf("Values.DashboardCPURequest %q: want a positive whole number of cores or millicores, such as 2 or 100m, or empty for no request", v.DashboardCPURequest)
}

// validateDashboardMemoryRequest refuses a memory request storageRE does not read: a
// positive whole number of Ki, Mi, Gi or Ti. Empty is no request. It runs with or
// without Dashboard, as validateDashboardCPURequest does, so a value is refused
// rather than ignored.
func (v Values) validateDashboardMemoryRequest() error {
	if v.DashboardMemoryRequest == "" || storageRE.MatchString(v.DashboardMemoryRequest) {
		return nil
	}
	return fmt.Errorf("Values.DashboardMemoryRequest %q: want a positive whole number of Ki, Mi, Gi or Ti, such as 512Mi, or empty for no request", v.DashboardMemoryRequest)
}

// dashboardResources is the dashboard container's share: a CPU request when
// Values.DashboardCPURequest is set and a memory request when
// Values.DashboardMemoryRequest is set, and no limit, so the container is
// Burstable. Both empty is nil, so the container renders no resources block, as
// it did before the requests.
func dashboardResources(v Values) *ContainerResources {
	requests := map[string]string{}
	if v.DashboardCPURequest != "" {
		requests["cpu"] = v.DashboardCPURequest
	}
	if v.DashboardMemoryRequest != "" {
		requests["memory"] = v.DashboardMemoryRequest
	}
	if len(requests) == 0 {
		return nil
	}
	return &ContainerResources{Requests: requests}
}

// validateTracker refuses the tracker values its pod cannot render: a DSN Secret
// name that is not a Secret name, a DSN Secret or a NoTrackerURL switch with no
// tracker to read it, and a tracker with no DSN Secret or no relay image. The
// relay's image is Values.ProxyImage, so an empty one leaves the sidecar with
// nothing to run; a rehearsal refuses the tracker, as it refuses the dashboard,
// since trackerd is a live-pod piece.
func (v Values) validateTracker() error {
	if !v.Tracker {
		if v.TrackerDSNSecret != "" {
			return errors.New("Values.TrackerDSNSecret is set but Values.Tracker is not: the DSN Secret belongs to the trackerd Deployment, so set Tracker or drop the name")
		}
		if v.NoTrackerURL {
			return errors.New("Values.NoTrackerURL is set but Values.Tracker is not: the switch holds TRACKER_URL back from the daemon while trackerd renders, and nothing renders trackerd without Tracker, so set Tracker or drop the switch")
		}
		return nil
	}
	if v.Rehearsal {
		return errors.New("Values.Tracker is set with Values.Rehearsal: the tracker is a live-pod piece, and a rehearsal never runs trackerd")
	}
	if v.TrackerDSNSecret == "" {
		return errors.New("Values.TrackerDSNSecret is empty: name the Secret whose dsn key holds the tracker's connection string, or trackerd starts with no DSN")
	}
	// The value is not echoed: a caller who pastes a DSN here would put its
	// password in the error, and this is the one field that can hold one.
	if !validDNS1123Subdomain(v.TrackerDSNSecret) {
		return errors.New("Values.TrackerDSNSecret: want the name of a Secret (a DNS-1123 subdomain), not a DSN")
	}
	if v.ProxyImage == "" {
		return errors.New("Values.Tracker is set but Values.ProxyImage is empty: the tracker-relay sidecar that publishes trackerd on TrackerPort runs that image, and an empty one has nothing to run")
	}
	return nil
}

// validateTrackerBackup refuses the backup values its CronJob cannot render: a
// backup with no tracker, since the dump reads the DSN trackerd reads, an empty
// postgres image, which has nothing to run, a claim size outside the grammar the
// other claims take, and a host path that is not absolute. A missing DSN Secret
// is validateTracker's refusal: the backup needs Tracker, so that check runs first.
func (v Values) validateTrackerBackup() error {
	if !v.TrackerBackup {
		return nil
	}
	switch {
	case !v.Tracker:
		return errors.New("Values.TrackerBackup is set but Values.Tracker is not: the dump reads the DSN the trackerd Deployment reads, so set Tracker or drop TrackerBackup")
	case v.TrackerBackupImage == "":
		return errors.New("Values.TrackerBackupImage is empty: name the postgres image the dump runs in, whose pg_dump must match the server's major version")
	case !storageRE.MatchString(v.TrackerBackupStorage):
		return fmt.Errorf("Values.TrackerBackupStorage %q: want a non-zero whole number and one of Ki, Mi, Gi or Ti, such as 5Gi", v.TrackerBackupStorage)
	case v.TrackerBackupHostPath != "" && !filepath.IsAbs(v.TrackerBackupHostPath):
		return fmt.Errorf("Values.TrackerBackupHostPath %q: want an absolute path, since the pod mounts the host directory", v.TrackerBackupHostPath)
	}
	return nil
}

// viewerEntry is the Secrets entry of the read-only Forgejo token the dashboard
// mounts, and whether Secrets names it.
func (v Values) viewerEntry() (manifestdata.SecretFile, bool) {
	return v.secretEntry(ViewerTokenFile)
}

// secretEntry is the Values.Secrets entry named name, and whether the render lists it.
func (v Values) secretEntry(name string) (manifestdata.SecretFile, bool) {
	for _, file := range v.Secrets {
		if file.Name == name {
			return file, true
		}
	}
	return manifestdata.SecretFile{}, false
}

// validateDoltBackupHostPath refuses a host path the pod could not use in
// place of the claim: a rehearsal, whose claim is read-only and never owns the
// live backups, and any directory but the one the Dolt container writes its
// backups to, which is what DoltBackupPath names.
func (v Values) validateDoltBackupHostPath() error {
	switch {
	case v.DoltBackupHostPath == "":
		return nil
	case v.Rehearsal:
		return errors.New("Values.DoltBackupHostPath is for a live render: a rehearsal mounts the dolt-backup claim read-only")
	case v.DoltBackupHostPath != DoltBackupPath:
		return fmt.Errorf("Values.DoltBackupHostPath %q: want %q, the host directory the Dolt container writes its backups to", v.DoltBackupHostPath, DoltBackupPath)
	}
	return nil
}

// validateTownStateBackupHostPath refuses a path the pod cannot mount: a
// relative one, since the volume is a hostPath and names a directory on the
// host; one that is not clean, since two spellings of a path would name two
// volumes; and one another mount already holds, since a container cannot mount
// two volumes at the same path. Empty means the pod mounts nothing, leaving the
// Deployment as it was.
func (v Values) validateTownStateBackupHostPath() error {
	path := v.TownStateBackupHostPath
	if path == "" {
		return nil
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("Values.TownStateBackupHostPath %q: want an absolute path, since the pod mounts the host directory", path)
	}
	if cleaned := filepath.Clean(path); cleaned != path {
		return fmt.Errorf("Values.TownStateBackupHostPath %q: want the clean path %q, since the pod mounts the directory at that exact path", path, cleaned)
	}
	for _, m := range mounts(v) {
		if m.Name != TownStateBackupVolume && m.MountPath == path {
			return fmt.Errorf("Values.TownStateBackupHostPath %q is the %s mount's path: name a host directory no other mount uses", path, m.Name)
		}
	}
	return nil
}

// validateCloudInputHostPaths holds the two cloud directories to the rules
// validateTownStateBackupHostPath states, each refusal naming its own field.
func (v Values) validateCloudInputHostPaths() error {
	for _, c := range []struct {
		field, path, volume string
	}{
		{"Values.CloudReportsHostPath", v.CloudReportsHostPath, CloudReportsVolume},
		{"Values.CloudReleasesHostPath", v.CloudReleasesHostPath, CloudReleasesVolume},
	} {
		if c.path == "" {
			continue
		}
		if !filepath.IsAbs(c.path) {
			return fmt.Errorf("%s %q: want an absolute path, since the pod mounts the host directory", c.field, c.path)
		}
		if cleaned := filepath.Clean(c.path); cleaned != c.path {
			return fmt.Errorf("%s %q: want the clean path %q, since the pod mounts the directory at that exact path", c.field, c.path, cleaned)
		}
		for _, m := range mounts(v) {
			if m.Name != c.volume && m.MountPath == c.path {
				return fmt.Errorf("%s %q is the %s mount's path: name a host directory no other mount uses", c.field, c.path, m.Name)
			}
		}
	}
	return nil
}

// validateRehearsal refuses a rehearsal that could render into a namespace the
// live render or its bindings own, and a rehearsal that asks for the write-capable
// om token.
func (v Values) validateRehearsal() error {
	if err := v.validateRehearsalNamespace(); err != nil {
		return err
	}
	if v.OMToken {
		return fmt.Errorf("Values.OMToken is true: a rehearsal may not mount the om token, a write-capable credential; the rehearsal mounts only the read-only forge viewer's token")
	}
	return nil
}

// validateRehearsalNamespace is the namespace rule every rehearsal object takes:
// the namespace is what keeps a rehearsal's objects apart from the live pod's, so
// it is required and may not be DefaultNamespace, the sweep's or cache trim's
// namespace, or the namespace of the Forgejo Service the rehearsal's own Service
// would shadow.
func (v Values) validateRehearsalNamespace() error {
	switch v.Namespace {
	case "":
		return fmt.Errorf("Values.Namespace is empty: a rehearsal names its own namespace, and may not use %q, the live namespace", DefaultNamespace)
	case DefaultNamespace:
		return fmt.Errorf("Values.Namespace %q: a rehearsal may not render into the live namespace %q; name its own", v.Namespace, DefaultNamespace)
	}
	for _, shared := range []struct{ name, owner string }{
		{SweepNamespace, "the sweep's Jobs"},
		{CacheTrimNamespace, "the CI cache trim's objects"},
		{v.ForgejoNamespace, "the Forgejo Service the rehearsal's own Service would shadow"},
	} {
		if v.Namespace == shared.name {
			return fmt.Errorf("Values.Namespace %q: a rehearsal may not render into the namespace of %s; name its own", v.Namespace, shared.owner)
		}
	}
	return nil
}

// cpuMillis reads a cpuRE-matched share as decimal millicores: "1" is "1000".
func cpuMillis(s string) string {
	if digits, ok := strings.CutSuffix(s, "m"); ok {
		return digits
	}
	return s + "000"
}

// cpuRequestAtMost reports whether a cpuRE-matched request is at most a limit,
// counted in millicores as text: no share overflows, and longer text is larger.
func cpuRequestAtMost(request, limit string) bool {
	r, l := cpuMillis(request), cpuMillis(limit)
	return len(r) < len(l) || (len(r) == len(l) && r <= l)
}

// validateDaemon refuses what the Deployment cannot be rendered from: an image
// that is not a digest, a missing single-owner acknowledgement on the live pod,
// a credential the Secrets list does not carry, a share, request or grace
// outside its grammar, and an environment entry the render cannot write.
func (v Values) validateDaemon() error {
	if err := v.validateImage(); err != nil {
		return err
	}
	switch {
	case !v.Rehearsal && !v.ConfirmContainerStopped:
		return errors.New("Values.ConfirmContainerStopped is false: the Docker Desktop container owns the town until it is stopped, so the Deployment is not rendered until the operator confirms the container is down")
	case v.CPU == "":
		return errors.New("Values.CPU is empty: no source gives the daemon's measured CPU share, so the render carries no default; pass the measured share")
	case !cpuRE.MatchString(v.CPU):
		return fmt.Errorf("Values.CPU %q: want a positive whole number of cores or millicores, such as 2 or 500m", v.CPU)
	case v.CPURequest != "" && !cpuRE.MatchString(v.CPURequest):
		return fmt.Errorf("Values.CPURequest %q: want a positive whole number of cores or millicores, such as 1 or 500m, or empty to ask for Values.CPU", v.CPURequest)
	case v.CPURequest != "" && !cpuRequestAtMost(v.CPURequest, v.CPU):
		return fmt.Errorf("Values.CPURequest %q: want at most Values.CPU %q, counted in millicores, since the API server refuses a request above its limit", v.CPURequest, v.CPU)
	case v.Memory == "":
		return errors.New("Values.Memory is empty: no source gives the daemon's measured memory share, so the render carries no default; pass the measured share")
	case !storageRE.MatchString(v.Memory):
		return fmt.Errorf("Values.Memory %q: want a non-zero whole number and one of Ki, Mi, Gi or Ti, such as 4Gi", v.Memory)
	case v.TerminationGraceSeconds < MinimumTerminationGraceSeconds:
		return fmt.Errorf("Values.TerminationGraceSeconds %d: want at least %d, the daemon's drain (the landing-step bound, the heartbeat grace and the Dolt stop) plus the margin, or the pod is SIGKILLed mid-drain", v.TerminationGraceSeconds, MinimumTerminationGraceSeconds)
	}
	if err := v.validateHostGateway(); err != nil {
		return err
	}
	if err := v.validateProxies(); err != nil {
		return err
	}
	if err := v.validatePolecatImage(); err != nil {
		return err
	}
	if err := v.validateCredentials(); err != nil {
		return err
	}
	if err := v.validateEnv(); err != nil {
		return err
	}
	return v.validateVolumes()
}

// validateImage refuses an image that is not the digest reference
// deploy/values/images.yaml writes: a tag would let a pod run a commit the values
// file does not name.
func (v Values) validateImage() error {
	if !imageRefRE.MatchString(v.Image) {
		return fmt.Errorf("Values.Image %q: want the daemon image by digest (repo@sha256:<64 lowercase hex>) from deploy/values/images.yaml; a tag is refused so the pod runs the commit the values file records", v.Image)
	}
	return nil
}

// validateProxies refuses a relay CPU share cpuRE does not read, a proxy image
// that is not a digest, and a proxy image on a live pod with no gateway address:
// a relay would listen on 127.0.0.1 and have no host to forward to. A CPU share
// and a tag are refused wherever they are set, a rehearsal included, so a wrong
// value is never silently ignored; the gateway is required only where the relays
// render, so a rehearsal carrying a proxy image still renders with none.
func (v Values) validateProxies() error {
	for _, f := range []struct{ name, value string }{
		{"GatewayProxyCPU", v.GatewayProxyCPU},
		{"RegistryProxyCPU", v.RegistryProxyCPU},
	} {
		if f.value != "" && !cpuRE.MatchString(f.value) {
			return fmt.Errorf("Values.%s %q: want a positive whole number of cores or millicores, such as 250m or 1", f.name, f.value)
		}
	}
	if v.ProxyImage == "" {
		return nil
	}
	if !imageRefRE.MatchString(v.ProxyImage) {
		return fmt.Errorf("Values.ProxyImage %q: want the proxy image by digest (repo@sha256:<64 lowercase hex>) that the registry serves, as Values.Image is; a tag is refused so the relays run the image the overseer read", v.ProxyImage)
	}
	if !v.Rehearsal && v.HostGatewayIP == "" {
		return fmt.Errorf("Values.ProxyImage %q: Values.HostGatewayIP is empty, so the registry-proxy and gateway-proxy relays would name no host; name the address the host registry and gateway answer on, or leave Values.ProxyImage empty for no relay", v.ProxyImage)
	}
	return nil
}

// validatePolecatImage refuses a polecat image that is not a digest, as
// validateImage refuses the daemon's: the annotation and the file carry the value
// the overseer read, so a tag would name whatever the registry holds at pull time.
// Empty is no image, and the pod carries neither the annotation nor the file.
func (v Values) validatePolecatImage() error {
	if v.PolecatImage == "" {
		return nil
	}
	if !imageRefRE.MatchString(v.PolecatImage) {
		return fmt.Errorf("Values.PolecatImage %q: want the polecat image by digest (repo@sha256:<64 lowercase hex>), as Values.Image is; a tag is refused so the pod's annotation names the image the overseer read", v.PolecatImage)
	}
	return nil
}

// validateHostGateway refuses a gateway address that names no other machine: a
// loopback or unspecified IPv4 address, an IPv6 address, and text that is not an
// address at all. The refusal carries the value, since the operator passed it.
func (v Values) validateHostGateway() error {
	if v.HostGatewayIP == "" {
		return nil
	}
	if !validIPv4(v.HostGatewayIP) {
		return fmt.Errorf("Values.HostGatewayIP %q: want a dotted IPv4 address such as 192.168.5.2", v.HostGatewayIP)
	}
	switch {
	case v.HostGatewayIP == "0.0.0.0":
		return fmt.Errorf("Values.HostGatewayIP %q: is the unspecified address, which names no machine; name the address the host gateway answers on", v.HostGatewayIP)
	case strings.HasPrefix(v.HostGatewayIP, "127."):
		return fmt.Errorf("Values.HostGatewayIP %q: is a loopback address, which names the pod's own network; name the address the host gateway answers on", v.HostGatewayIP)
	}
	return nil
}

// validIPv4 reports whether s is a dotted-quad IPv4 address: four decimal
// octets, no leading zero, each 0 to 255. It is written here because the import
// rule forbids the net package, which gives the renderer a socket.
func validIPv4(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 4 {
		return false
	}
	for _, part := range parts {
		if part == "" || len(part) > 3 || (len(part) > 1 && part[0] == '0') {
			return false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
		if n, err := strconv.Atoi(part); err != nil || n > 255 {
			return false
		}
	}
	return true
}

// validateCredentials holds the two mounts the command line names to the
// Secrets the render writes: a flag whose Secret is absent names a file the pod
// would never have. The forge token is the entry forgeTokenFile names.
func (v Values) validateCredentials() error {
	has := make(map[string]bool, len(v.Secrets))
	for _, file := range v.Secrets {
		has[file.Name] = true
	}
	if v.OMToken && !has[OMTokenFile] {
		return fmt.Errorf("Values.OMToken is true and Values.Secrets has no %q entry: the pod would mount a Secret the render never wrote", OMTokenFile)
	}
	if v.ForgeHost == "" {
		return nil
	}
	if forge := v.forgeTokenFile(); !has[forge] {
		return fmt.Errorf("Values.ForgeHost is %q and Values.Secrets has no %q entry: the pod would mount a Secret the render never wrote", v.ForgeHost, forge)
	}
	if err := validForgeHost(v.ForgeHost); err != nil {
		return fmt.Errorf("Values.ForgeHost %q: %w", v.ForgeHost, err)
	}
	return nil
}

// validForgeHost refuses a host the entrypoint would refuse: the container's
// command line carries it, and the entrypoint checks the same shape
// (config.ForgeHostPattern), so the render cannot write a pod that starts and
// then refuses its own argument.
func validForgeHost(host string) error {
	m := forgeHostRE.FindStringSubmatch(host)
	if m == nil {
		return errors.New("want a bare host:port (no scheme, path, login, space or leading dash)")
	}
	port, err := strconv.Atoi(m[1])
	if err != nil || port < 1 || port > 65535 {
		return errors.New("has a port that is not 1 to 65535")
	}
	return nil
}

// validateEnv refuses an environment entry the render cannot write: a key that
// is not a variable name, a key the pod sets or drops itself, a name with no
// decision in podEnvDecisions, a value that looks like a secret, or a Dolt name
// whose value is not the one the pod's alias or claim gives it. A dropped name
// is refused rather than discarded, so a caller's value never vanishes without
// a reason. The refusal names the key and never the value.
func (v Values) validateEnv() error {
	for _, name := range sortedKeys(v.Env) {
		decision, decided := podEnvDecisions[name]
		switch {
		case !envNameRE.MatchString(name):
			return fmt.Errorf("Values.Env[%q]: want an environment variable name", name)
		case name == forgejoAPIURLEnv:
			return fmt.Errorf("Values.Env[%q]: the pod sets this variable itself from Values.ForgeHost when one is given, so a caller's value would be dropped", name)
		case name == TrackerURLEnv:
			return fmt.Errorf("Values.Env[%q]: the pod sets this variable itself from Values.Tracker when the tracker is rendered, so a caller's value would be dropped", name)
		case name == BdGatewayURLEnv || name == BdGatewayTokenFileEnv:
			return fmt.Errorf("Values.Env[%q]: the pod names this variable itself from Values.BdGatewayURL or Values.DaemonBdGatewayURL, so a caller's value is refused, not mixed with it", name)
		case name == storypointsEmbedURLEnv:
			return fmt.Errorf("Values.Env[%q]: the pod sets this variable itself, to the host's Ollama, so a caller's value would be dropped", name)
		case decision.value != "":
			return fmt.Errorf("Values.Env[%q]: the pod sets this variable itself, so a caller's value would be dropped", name)
		case decision.drop != "":
			return fmt.Errorf("Values.Env[%q]: the pod drops this variable, so a caller's value would be dropped silently; remove the entry", name)
		case !decided:
			return fmt.Errorf("Values.Env[%q]: the pod has no decision for this name; record it in podEnvDecisions as kept, set by the pod, or dropped with a reason", name)
		case looksLikeSecret(name, v.Env[name]):
			return fmt.Errorf("Values.Env[%q]: the value looks like a secret; the pod reads credentials from its mounted Secrets, so the manifest never carries one", name)
		case name == doltServerHostEnv && v.Env[name] != DoltHostName:
			return fmt.Errorf("Values.Env[%q] = %q: want %q, the name the hostAliases entry maps to the host gateway (gt-h6d5yb)", name, v.Env[name], DoltHostName)
		case name == doltBackupRootEnv && v.Env[name] != DoltBackupPath:
			return fmt.Errorf("Values.Env[%q] = %q: want %q, where the dolt-backup claim is mounted (gt-h6d5yb)", name, v.Env[name], DoltBackupPath)
		}
	}
	return nil
}

// validateVolumes refuses two Secret files whose volume names collide or do not
// fit a volume name, since the pod could not mount both. The openshell volume is
// rendered beside them, so a file that would take its name is refused too.
func (v Values) validateVolumes() error {
	seen := map[string]string{secretVolumeName(manifestdata.OpenShellEntry.Name): manifestdata.OpenShellEntry.Name}
	for _, file := range v.Secrets {
		name := secretVolumeName(file.Name)
		if len(name) > 63 {
			return fmt.Errorf("Values.Secrets %q: the volume name %q is longer than 63 characters", file.Name, name)
		}
		if other, ok := seen[name]; ok {
			return fmt.Errorf("Values.Secrets %q and %q: both render the volume name %q", other, file.Name, name)
		}
		seen[name] = file.Name
	}
	return nil
}

// validateSecrets refuses the entries a Secret cannot be rendered from. The
// entries are re-checked because Values is a caller's value: the renderer does
// not trust the manifest parser to have run.
func (v Values) validateSecrets() error {
	if len(v.Secrets) == 0 {
		return errors.New("Values.Secrets is empty: name at least one entry of deploy/daemon/secrets.yaml, or the daemon would render with no token")
	}
	seen := make(map[string]bool, len(v.Secrets))
	for i, file := range v.Secrets {
		if err := validSecretFileName(file.Name); err != nil {
			return fmt.Errorf("Values.Secrets[%d] %q %w", i, file.Name, err)
		}
		if seen[file.Name] {
			return fmt.Errorf("Values.Secrets[%d] %q: the entry is listed more than once, and two Secrets would share a name", i, file.Name)
		}
		seen[file.Name] = true
		if name := SecretNamePrefix + file.Name; !validDNS1123Subdomain(name) {
			return fmt.Errorf("Values.Secrets[%d] %q: the Secret name %q is not a DNS-1123 subdomain", i, file.Name, name)
		}
	}
	return nil
}

// validSecretFileName refuses a name that is not one plain file in the config
// directory. An absolute path, a separator or a .. would make the rendered
// Secret name, or the file the operator fills it from, name something else.
func validSecretFileName(name string) error {
	switch {
	case name == "":
		return errors.New("has no name")
	case strings.HasPrefix(name, "/"):
		return errors.New("is an absolute path; the manifest lists a file in the config directory")
	case strings.ContainsAny(name, `/\`):
		return errors.New("names a path, not a file in the config directory")
	case name == "." || name == "..":
		return errors.New("is . or .., which name no file in the config directory")
	case strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }):
		return errors.New("holds a control character, which no file name can carry")
	}
	return nil
}

// The secret-look rule is config.LooksLikeSecret's (internal/config/secrets.go),
// restated here because the import rule keeps internal/config out of the
// renderer. TestLooksLikeSecretMatchesConfig holds the two to one table; a
// change to either without the other fails it.
const minSecretLen = 16

var (
	// secretValuePrefixes start the tokens of common providers.
	secretValuePrefixes = []string{
		"sk-", "sk_", "ghp_", "gho_", "ghu_", "ghs_", "github_pat_", "glpat-",
		"xoxb-", "xoxp-", "xapp-", "AKIA", "AIza", "ya29.",
	}
	// secretKeyMarkers mark an env key whose value is a credential.
	secretKeyMarkers = []string{
		"TOKEN", "API_KEY", "APIKEY", "SECRET", "PASSWORD", "PASSWD", "PASSPHRASE",
		"ACCESS_KEY", "PRIVATE_KEY",
	}
	// temporaryKeyIDShape is an AWS temporary access key ID: ASIA and then only
	// upper-case letters and digits.
	temporaryKeyIDRE = regexp.MustCompile(`^ASIA[0-9A-Z]+$`)
)

// looksLikeSecret reports whether value, set for env key, is a literal token:
// at least minSecretLen characters with no whitespace, not a reference, a path,
// a URL or a number, and either starting with a known token prefix or set for a
// key that names a credential.
func looksLikeSecret(key, value string) bool {
	v := strings.TrimSpace(value)
	if len(v) < minSecretLen || strings.ContainsAny(v, " \t\n") {
		return false
	}
	if envRefRE.MatchString(v) || strings.HasPrefix(v, "/") || strings.HasPrefix(v, "~") || strings.Contains(v, "://") {
		return false
	}
	if strings.Trim(v, "0123456789") == "" {
		return false
	}
	for _, p := range secretValuePrefixes {
		if strings.HasPrefix(v, p) {
			return true
		}
	}
	if temporaryKeyIDRE.MatchString(v) {
		return true
	}
	k := strings.ToUpper(key)
	for _, m := range secretKeyMarkers {
		if strings.Contains(k, m) {
			return true
		}
	}
	return false
}

// validDNS1123Label reports whether name is a DNS-1123 label: lowercase
// alphanumerics and interior hyphens, at most 63 characters.
func validDNS1123Label(name string) bool {
	return len(name) <= 63 && dns1123LabelRE.MatchString(name)
}

// validDNS1123Subdomain reports whether name is a DNS-1123 subdomain: labels
// joined by dots, at most 253 characters.
func validDNS1123Subdomain(name string) bool {
	if len(name) > 253 {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if !validDNS1123Label(label) {
			return false
		}
	}
	return true
}

// Render writes m to w as one multi-document YAML stream, or returns the reason
// the stream could not be written.
func Render(w io.Writer, m Manifests) error {
	docs := make([]any, 0, 10+len(m.Secrets)+len(m.Static))
	docs = append(docs, m.Namespace, m.ServiceAccount)
	// Build fills Static only when Values.IncludeStatic is set. Its documents are
	// written as the bytes they were reviewed in, in Build's order.
	for _, object := range m.Static {
		docs = append(docs, rawDocument(object.Doc))
	}
	docs = append(docs, m.TownStateClaim, m.LandingWorkClaim)
	// Build leaves the dolt-backup claim nil when a host path replaces it, so a
	// nil claim is one that was not rendered and is not written.
	if m.DoltBackupClaim != nil {
		docs = append(docs, *m.DoltBackupClaim)
	}
	// Build leaves the tracker-backup claim zero unless Values.TrackerBackup is set.
	if m.TrackerBackupClaim.Kind != "" {
		docs = append(docs, m.TrackerBackupClaim)
	}
	// Build leaves the bd gateway claim zero unless Values.BdGatewayImage is set.
	if m.BdGatewayClaim.Kind != "" {
		docs = append(docs, m.BdGatewayClaim)
	}
	// The log claim follows the workspace claim, and is zero under the same condition.
	if m.BdGatewayLogClaim.Kind != "" {
		docs = append(docs, m.BdGatewayLogClaim)
	}
	docs = append(docs, m.ForgejoService)
	// Build leaves the dashboard objects zero unless Values.Dashboard is set, so a
	// zero object is one that was not rendered and is not written.
	if m.DashboardService.Kind != "" {
		docs = append(docs, m.DashboardService)
	}
	// Build leaves the tracker Service zero unless Values.Tracker is set.
	if m.TrackerService.Kind != "" {
		docs = append(docs, m.TrackerService)
	}
	// Build leaves the bd gateway Service and its push Service zero unless
	// Values.BdGatewayImage is set.
	if m.BdGatewayService.Kind != "" {
		docs = append(docs, m.BdGatewayService)
	}
	if m.BdGatewayPushService.Kind != "" {
		docs = append(docs, m.BdGatewayPushService)
	}
	for _, s := range m.Secrets {
		docs = append(docs, s)
	}
	// Build leaves the deployer's named-Secrets grant zero when the render holds
	// no Secrets, so a zero object is one that was not rendered and is not written.
	if m.SecretNamesRole.Kind != "" {
		docs = append(docs, m.SecretNamesRole)
	}
	if m.SecretNamesBinding.Kind != "" {
		docs = append(docs, m.SecretNamesBinding)
	}
	docs = append(docs, m.Deployment)
	if m.DashboardDeployment.Kind != "" {
		docs = append(docs, m.DashboardDeployment)
	}
	// Build leaves the tracker Deployment zero unless Values.Tracker is set.
	if m.TrackerDeployment.Kind != "" {
		docs = append(docs, m.TrackerDeployment)
	}
	// Build leaves the bd gateway Deployment zero unless Values.BdGatewayImage is set.
	if m.BdGatewayDeployment.Kind != "" {
		docs = append(docs, m.BdGatewayDeployment)
	}
	// Build leaves the tracker-backup CronJob zero unless Values.TrackerBackup is set.
	if m.TrackerBackupCronJob.Kind != "" {
		docs = append(docs, m.TrackerBackupCronJob)
	}
	// Build leaves a binding zero in a rehearsal, so a zero binding is one that
	// was not rendered and is not written.
	if m.SweepRoleBinding.Kind != "" {
		docs = append(docs, m.SweepRoleBinding)
	}
	if m.CacheTrimRoleBinding.Kind != "" {
		docs = append(docs, m.CacheTrimRoleBinding)
	}
	if m.SweepReaderBinding.Kind != "" {
		docs = append(docs, m.SweepReaderBinding)
	}
	return encodeStream(w, docs...)
}

// rawDocument is one document Render writes as its original bytes rather than
// re-encoding it, so an applied static object is the text that was reviewed.
type rawDocument []byte

// encodeStream writes docs in order: a rawDocument as its bytes, and every
// other document encoded as YAML with a two-space indent. Documents are
// separated by a "---" line.
func encodeStream(w io.Writer, docs ...any) error {
	var buf bytes.Buffer
	for i, doc := range docs {
		if i > 0 {
			buf.WriteString("---\n")
		}
		if raw, ok := doc.(rawDocument); ok {
			buf.Write(bytes.TrimRight(raw, "\n"))
			buf.WriteByte('\n')
			continue
		}
		if err := encodeInto(&buf, doc); err != nil {
			return err
		}
	}
	if _, err := w.Write(buf.Bytes()); err != nil {
		return fmt.Errorf("writing the manifest: %w", err)
	}
	return nil
}

// encodeInto writes one document to buf, without the stream's separators.
func encodeInto(buf *bytes.Buffer, doc any) error {
	enc := yaml.NewEncoder(buf)
	enc.SetIndent(2)
	err := enc.Encode(doc)
	if closeErr := enc.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("encoding the manifest: %w", err)
	}
	return nil
}

// YAML writes v to w as one YAML document, or returns the reason it could not
// be written.
func YAML(w io.Writer, v any) error {
	return encodeStream(w, v)
}

// TypeMeta is the apiVersion and kind every object carries.
type TypeMeta struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
}

// ObjectMeta is the subset of an object's metadata the manifests set.
type ObjectMeta struct {
	Name        string            `yaml:"name"`
	Namespace   string            `yaml:"namespace,omitempty"`
	Labels      map[string]string `yaml:"labels,omitempty"`
	Annotations map[string]string `yaml:"annotations,omitempty"`
}

// Namespace is the cluster-scoped v1 Namespace the other objects land in.
type Namespace struct {
	TypeMeta `yaml:",inline"`
	Metadata ObjectMeta `yaml:"metadata"`
}

// PersistentVolumeClaim is the subset of v1's PersistentVolumeClaim the builder
// renders.
type PersistentVolumeClaim struct {
	TypeMeta `yaml:",inline"`
	Metadata ObjectMeta `yaml:"metadata"`
	Spec     PVCSpec    `yaml:"spec"`
}

// PVCSpec is the subset of a claim's spec the builder sets.
type PVCSpec struct {
	AccessModes      []string             `yaml:"accessModes"`
	StorageClassName string               `yaml:"storageClassName"`
	Resources        ResourceRequirements `yaml:"resources"`
}

// ResourceRequirements is the claim's requested storage.
type ResourceRequirements struct {
	Requests map[string]string `yaml:"requests"`
}

// Service is the subset of v1's Service the builder renders.
type Service struct {
	TypeMeta `yaml:",inline"`
	Metadata ObjectMeta  `yaml:"metadata"`
	Spec     ServiceSpec `yaml:"spec"`
}

// ServiceSpec is the subset of a Service's spec the builder sets. An
// ExternalName Service answers with the target's DNS record, so it selects no
// pod, and the ports are published for a reader, not forwarded. A ClusterIP
// Service forwards its ports to the pods its selector names, and carries no
// external name.
type ServiceSpec struct {
	Type         string            `yaml:"type"`
	ExternalName string            `yaml:"externalName,omitempty"`
	Selector     map[string]string `yaml:"selector,omitempty"`
	Ports        []ServicePort     `yaml:"ports"`
	// PublishNotReadyAddresses publishes a selected pod before its readiness
	// probe passes, so a reader reaches a pod that is starting up. It is false on
	// every Service but the gateway's push listener, and omitted then, so those
	// Services render byte-identically to the render before the field.
	PublishNotReadyAddresses bool `yaml:"publishNotReadyAddresses,omitempty"`
}

// ServicePort is one port the Service publishes.
type ServicePort struct {
	Name     string `yaml:"name"`
	Port     int32  `yaml:"port"`
	Protocol string `yaml:"protocol"`
}

// Secret is the subset of v1's Secret the builder renders: placeholder keys with
// no value.
type Secret struct {
	TypeMeta   `yaml:",inline"`
	Metadata   ObjectMeta        `yaml:"metadata"`
	Type       string            `yaml:"type"`
	StringData map[string]string `yaml:"stringData"`
}

// ServiceAccount is the v1 ServiceAccount the pod runs as.
type ServiceAccount struct {
	TypeMeta `yaml:",inline"`
	Metadata ObjectMeta `yaml:"metadata"`
}

// Role is the subset of rbac.authorization.k8s.io/v1's Role the builder renders:
// its rules, in order.
type Role struct {
	TypeMeta `yaml:",inline"`
	Metadata ObjectMeta   `yaml:"metadata"`
	Rules    []PolicyRule `yaml:"rules"`
}

// PolicyRule is one rule of a Role: the API groups, resources, verbs and, when
// the grant is by name, the resource names it covers.
type PolicyRule struct {
	APIGroups     []string `yaml:"apiGroups"`
	Resources     []string `yaml:"resources"`
	Verbs         []string `yaml:"verbs"`
	ResourceNames []string `yaml:"resourceNames,omitempty"`
}

// RoleBinding is the subset of rbac.authorization.k8s.io/v1's RoleBinding the
// builder renders: one RoleRef and its subjects.
type RoleBinding struct {
	TypeMeta `yaml:",inline"`
	Metadata ObjectMeta `yaml:"metadata"`
	RoleRef  RoleRef    `yaml:"roleRef"`
	Subjects []Subject  `yaml:"subjects"`
}

// ClusterRoleBinding is the same shape, cluster-scoped.
type ClusterRoleBinding struct {
	TypeMeta `yaml:",inline"`
	Metadata ObjectMeta `yaml:"metadata"`
	RoleRef  RoleRef    `yaml:"roleRef"`
	Subjects []Subject  `yaml:"subjects"`
}

// RoleRef names the Role or ClusterRole a binding grants.
type RoleRef struct {
	APIGroup string `yaml:"apiGroup"`
	Kind     string `yaml:"kind"`
	Name     string `yaml:"name"`
}

// Subject is one holder of a binding's grant.
type Subject struct {
	Kind      string `yaml:"kind"`
	Name      string `yaml:"name"`
	Namespace string `yaml:"namespace,omitempty"`
}

// Deployment is the subset of apps/v1's Deployment the builder renders.
type Deployment struct {
	TypeMeta `yaml:",inline"`
	Metadata ObjectMeta     `yaml:"metadata"`
	Spec     DeploymentSpec `yaml:"spec"`
	// headComment is a comment the render writes above the object, such as the
	// note that Values.ProxyImage is empty. It is not encoded as a field: the
	// YAML encoder skips an unexported one, and MarshalYAML moves it to the
	// node's head comment.
	headComment string
}

// MarshalYAML writes the Deployment, and opens it with noHostAliasComment when
// the pod carries no hostAlias: a reader of a manifest must not take the Dolt
// name for something this pod resolves. It adds the builder's own headComment
// on the next line when there is one.
func (d Deployment) MarshalYAML() (any, error) {
	// plain has no MarshalYAML, so encoding it cannot recurse into this method.
	type plain Deployment
	node := &yaml.Node{}
	err := node.Encode(plain(d))
	if err == nil {
		var comments []string
		if len(d.Spec.Template.Spec.HostAliases) == 0 {
			comments = append(comments, noHostAliasComment)
		}
		if d.headComment != "" {
			comments = append(comments, d.headComment)
		}
		node.HeadComment = strings.Join(comments, "\n")
	}
	return node, err
}

// DeploymentSpec is the subset of a Deployment's spec the builder sets.
type DeploymentSpec struct {
	Replicas int32              `yaml:"replicas"`
	Strategy DeploymentStrategy `yaml:"strategy"`
	Selector LabelSelector      `yaml:"selector"`
	Template PodTemplate        `yaml:"template"`
}

// DeploymentStrategy is how a rollout replaces the pod; Recreate stops the old
// pod before the new one starts, so two daemons never hold the town's volume.
// RollingUpdate starts the new pod before the old one stops; its bounds say how far
// the pod count may dip and rise, and a nil RollingUpdate is left out of the manifest.
type DeploymentStrategy struct {
	Type          string                 `yaml:"type"`
	RollingUpdate *RollingUpdateStrategy `yaml:"rollingUpdate,omitempty"`
}

// RollingUpdateStrategy is the bound a RollingUpdate keeps. Each field is a pointer
// so a zero renders: maxUnavailable 0 is the setting that keeps every pod serving.
type RollingUpdateStrategy struct {
	MaxUnavailable *int32 `yaml:"maxUnavailable,omitempty"`
	MaxSurge       *int32 `yaml:"maxSurge,omitempty"`
}

// LabelSelector is the subset of a selector the Deployment sets.
type LabelSelector struct {
	MatchLabels map[string]string `yaml:"matchLabels"`
}

// PodTemplate is the pod the Deployment creates.
type PodTemplate struct {
	Metadata PodTemplateMeta `yaml:"metadata"`
	Spec     PodSpec         `yaml:"spec"`
}

// PodTemplateMeta is the pod's labels and annotations; a template carries no name
// or namespace. A change to the template, annotations included, is a rollout.
type PodTemplateMeta struct {
	Labels      map[string]string `yaml:"labels"`
	Annotations map[string]string `yaml:"annotations,omitempty"`
}

// PodSpec is the subset of a pod's spec the builder sets. A nil
// TerminationGracePeriodSeconds omits the field, so the pod takes the cluster's
// default; a set value renders even when it is zero.
type PodSpec struct {
	ServiceAccountName            string              `yaml:"serviceAccountName,omitempty"`
	AutomountServiceAccountToken  *bool               `yaml:"automountServiceAccountToken,omitempty"`
	SecurityContext               *PodSecurityContext `yaml:"securityContext,omitempty"`
	HostAliases                   []HostAlias         `yaml:"hostAliases,omitempty"`
	TerminationGracePeriodSeconds *int64              `yaml:"terminationGracePeriodSeconds,omitempty"`
	// InitContainers carries the native sidecars: a container with restartPolicy
	// Always, which the kubelet stops only after every regular container has exited.
	InitContainers []Container `yaml:"initContainers,omitempty"`
	Containers     []Container `yaml:"containers"`
	Volumes        []Volume    `yaml:"volumes,omitempty"`
	// RestartPolicy is Never on a Job's pod, so a failed container fails the pod and
	// the Job's backoffLimit counts it. Empty takes the API's default.
	RestartPolicy string `yaml:"restartPolicy,omitempty"`
	// ShareProcessNamespace makes the pod's containers share one process table. Set
	// on the daemon pod alone: the pod's pause container is then PID 1 and reaps the
	// children the daemon's finished commands leave, which no other pod in the render
	// needs.
	ShareProcessNamespace *bool `yaml:"shareProcessNamespace,omitempty"`
}

// PodSecurityContext is the identity a pod runs as when the builder pins it. The
// daemon pod pins none and takes the image's user, so only a pod that must write
// a claim under a known owner sets it.
type PodSecurityContext struct {
	RunAsUser  *int64 `yaml:"runAsUser,omitempty"`
	RunAsGroup *int64 `yaml:"runAsGroup,omitempty"`
	// FSGroup is the group the Secret volumes are readable by. The daemon pod sets
	// none while its image runs as root (openShellVolume's comment).
	FSGroup *int64 `yaml:"fsGroup,omitempty"`
}

// HostAlias is one /etc/hosts entry the pod's containers share: every hostname
// resolves to IP.
type HostAlias struct {
	IP        string   `yaml:"ip"`
	Hostnames []string `yaml:"hostnames"`
}

// CronJob is the subset of batch/v1's CronJob the builder renders.
type CronJob struct {
	TypeMeta `yaml:",inline"`
	Metadata ObjectMeta  `yaml:"metadata"`
	Spec     CronJobSpec `yaml:"spec"`
}

// CronJobSpec is the subset of a CronJob's spec the builder sets: when a run starts,
// what a run does while the last one is still going, and how many finished Jobs the
// cluster keeps.
type CronJobSpec struct {
	Schedule                   string      `yaml:"schedule"`
	ConcurrencyPolicy          string      `yaml:"concurrencyPolicy"`
	SuccessfulJobsHistoryLimit int32       `yaml:"successfulJobsHistoryLimit"`
	FailedJobsHistoryLimit     int32       `yaml:"failedJobsHistoryLimit"`
	JobTemplate                JobTemplate `yaml:"jobTemplate"`
}

// JobTemplate is the Job a run creates.
type JobTemplate struct {
	Spec JobSpec `yaml:"spec"`
}

// JobSpec is the subset of a Job's spec the builder sets: how many times a failed
// pod is retried, and the deadline after which a hung run is ended.
type JobSpec struct {
	BackoffLimit          int32       `yaml:"backoffLimit"`
	ActiveDeadlineSeconds int64       `yaml:"activeDeadlineSeconds"`
	Template              PodTemplate `yaml:"template"`
}

// Container is the subset of one container the builder sets. Command replaces
// the image's entrypoint, which the seed helper uses to run a plain sleep; the
// daemon container carries none and runs the entrypoint.
type Container struct {
	Name       string              `yaml:"name"`
	Image      string              `yaml:"image"`
	Command    []string            `yaml:"command,omitempty"`
	Args       []string            `yaml:"args,omitempty"`
	WorkingDir string              `yaml:"workingDir,omitempty"`
	Env        []EnvVar            `yaml:"env,omitempty"`
	Resources  *ContainerResources `yaml:"resources,omitempty"`
	// Ports are the ports the container declares. Only the gateway declares one,
	// its push listener, so the pod's spec names the port its push Service
	// forwards to; every other container omits the field.
	Ports          []ContainerPort `yaml:"ports,omitempty"`
	VolumeMounts   []VolumeMount   `yaml:"volumeMounts,omitempty"`
	StartupProbe   *Probe          `yaml:"startupProbe,omitempty"`
	ReadinessProbe *Probe          `yaml:"readinessProbe,omitempty"`
	LivenessProbe  *Probe          `yaml:"livenessProbe,omitempty"`
	// RestartPolicy is Always on a native sidecar (an init container), and empty on
	// every other container.
	RestartPolicy string `yaml:"restartPolicy,omitempty"`
	// SecurityContext is the container's privilege setting. Nil, the container
	// carries none, as every container did before the bd gateway.
	SecurityContext *ContainerSecurityContext `yaml:"securityContext,omitempty"`
}

// ContainerPort is one port a container declares: a name, the port its process
// listens on, and the protocol.
type ContainerPort struct {
	Name          string `yaml:"name"`
	ContainerPort int32  `yaml:"containerPort"`
	Protocol      string `yaml:"protocol"`
}

// ContainerSecurityContext is the container's privilege setting. Each field is a
// pointer, so an explicit false is written rather than dropped as the zero value.
type ContainerSecurityContext struct {
	AllowPrivilegeEscalation *bool         `yaml:"allowPrivilegeEscalation,omitempty"`
	ReadOnlyRootFilesystem   *bool         `yaml:"readOnlyRootFilesystem,omitempty"`
	Capabilities             *Capabilities `yaml:"capabilities,omitempty"`
}

// Capabilities is the Linux capabilities a container drops.
type Capabilities struct {
	Drop []string `yaml:"drop,omitempty"`
}

// EnvVar is one environment entry: a literal value, or the key of a Secret. A
// credential is named through ValueFrom, so its bytes never enter the manifest.
type EnvVar struct {
	Name      string        `yaml:"name"`
	Value     string        `yaml:"value,omitempty"`
	ValueFrom *EnvVarSource `yaml:"valueFrom,omitempty"`
}

// MarshalYAML keeps a literal entry's value in the manifest even when it is
// empty, so a variable set to "" renders as `value: ""` and a reader can tell
// it from one whose value was never given. A Secret-backed entry
// carries no value.
func (e EnvVar) MarshalYAML() (any, error) {
	written := struct {
		Name      string        `yaml:"name"`
		Value     *string       `yaml:"value,omitempty"`
		ValueFrom *EnvVarSource `yaml:"valueFrom,omitempty"`
	}{Name: e.Name, ValueFrom: e.ValueFrom}
	if e.ValueFrom == nil {
		written.Value = &e.Value
	}
	return written, nil
}

// EnvVarSource is where one environment value comes from.
type EnvVarSource struct {
	SecretKeyRef *SecretKeySelector `yaml:"secretKeyRef,omitempty"`
}

// SecretKeySelector names one key of a Secret in the pod's namespace.
type SecretKeySelector struct {
	Name string `yaml:"name"`
	Key  string `yaml:"key"`
}

// ContainerResources is a container's share. The proxies and the tracker set requests
// equal to limits, so the scheduler promises the share and the container cannot burst
// into a neighbor. The bd gateway sets a request alone, so it carries no limit.
type ContainerResources struct {
	Requests map[string]string `yaml:"requests"`
	Limits   map[string]string `yaml:"limits,omitempty"`
}

// VolumeMount is where one volume appears in the container. A subPath mounts one
// key of a Secret volume as a single file.
type VolumeMount struct {
	Name      string `yaml:"name"`
	MountPath string `yaml:"mountPath"`
	SubPath   string `yaml:"subPath,omitempty"`
	ReadOnly  bool   `yaml:"readOnly,omitempty"`
}

// Volume is one pod volume: a claim, an emptyDir, a Secret or a downward-API file.
type Volume struct {
	Name                  string                   `yaml:"name"`
	PersistentVolumeClaim *PVCVolumeSource         `yaml:"persistentVolumeClaim,omitempty"`
	HostPath              *HostPathVolumeSource    `yaml:"hostPath,omitempty"`
	EmptyDir              *EmptyDirVolumeSource    `yaml:"emptyDir,omitempty"`
	Secret                *SecretVolumeSource      `yaml:"secret,omitempty"`
	DownwardAPI           *DownwardAPIVolumeSource `yaml:"downwardAPI,omitempty"`
}

// hostPathDirectory is the hostPath type that requires the path to be an
// existing directory, so the pod never starts on a path the host lacks.
const hostPathDirectory = "Directory"

// HostPathVolumeSource is a directory on the node the pod runs on.
type HostPathVolumeSource struct {
	Path string `yaml:"path"`
	Type string `yaml:"type"`
}

// DownwardAPIVolumeSource projects pod metadata into files: each item is one
// file, named by its path, holding the field the item selects.
type DownwardAPIVolumeSource struct {
	DefaultMode *int32                  `yaml:"defaultMode,omitempty"`
	Items       []DownwardAPIVolumeFile `yaml:"items"`
}

// DownwardAPIVolumeFile is one projected file and the field it holds.
type DownwardAPIVolumeFile struct {
	Path     string               `yaml:"path"`
	FieldRef *ObjectFieldSelector `yaml:"fieldRef,omitempty"`
}

// ObjectFieldSelector names a metadata field, such as an annotation by key.
type ObjectFieldSelector struct {
	FieldPath string `yaml:"fieldPath"`
}

// PVCVolumeSource names the claim a volume carries.
type PVCVolumeSource struct {
	ClaimName string `yaml:"claimName"`
}

// EmptyDirVolumeSource is an emptyDir with no size limit. An empty Medium is the
// node's disk; Memory is tmpfs, and its bytes count against the pod's memory limit.
type EmptyDirVolumeSource struct {
	Medium string `yaml:"medium,omitempty"`
}

// SecretVolumeSource names the Secret a volume carries.
type SecretVolumeSource struct {
	SecretName  string      `yaml:"secretName"`
	DefaultMode *int32      `yaml:"defaultMode,omitempty"`
	Items       []KeyToPath `yaml:"items,omitempty"`
}

// KeyToPath maps one key of a Secret to the path it takes in its volume.
type KeyToPath struct {
	Key  string `yaml:"key"`
	Path string `yaml:"path"`
}

// Probe is a readiness, liveness or startup check: a command whose zero exit passes,
// or an HTTP GET that answers 200 to 399.
type Probe struct {
	Exec                *ExecAction    `yaml:"exec,omitempty"`
	HTTPGet             *HTTPGetAction `yaml:"httpGet,omitempty"`
	InitialDelaySeconds int32          `yaml:"initialDelaySeconds,omitempty"`
	PeriodSeconds       int32          `yaml:"periodSeconds,omitempty"`
	TimeoutSeconds      int32          `yaml:"timeoutSeconds,omitempty"`
	FailureThreshold    int32          `yaml:"failureThreshold,omitempty"`
}

// ExecAction is a probe command.
type ExecAction struct {
	Command []string `yaml:"command"`
}

// HTTPGetAction is a probe that GETs Path on Port of the container.
type HTTPGetAction struct {
	Path string `yaml:"path"`
	Port int32  `yaml:"port"`
}
