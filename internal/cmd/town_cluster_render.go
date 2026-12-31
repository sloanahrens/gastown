package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	daemonfiles "github.com/steveyegge/gastown/deploy/daemon"
	"github.com/steveyegge/gastown/deploy/k8s"
	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	k8speopleeater "github.com/steveyegge/gastown/deploy/k8s/peopleeater"
	"github.com/steveyegge/gastown/deploy/k8s/sbx"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/manifestdata"
	"github.com/steveyegge/gastown/internal/workspace"
)

// secretsManifestRelPath is the secrets manifest under the repo directory: the
// same file the compose render reads, so the pod mounts the list the container
// mounts.
var secretsManifestRelPath = filepath.Join("deploy", "daemon", "secrets.yaml")

var townClusterCmd = &cobra.Command{
	Use:   "cluster",
	Short: "Render the daemon's control-cluster manifests",
	Long: `Turn the image values file and the daemon's manifests into the files the
operator applies to the control cluster. The render is a file write: nothing
is applied and no cluster is contacted.`,
	RunE: requireSubcommand,
}

var townClusterRenderCmd = &cobra.Command{
	Use:   "render",
	Short: "Write the daemon's manifests in apply order and print the Secret commands",
	Long: `Write one numbered file per object into --out, in apply order: the namespace,
the claims, the service account, the Forgejo Service, the bindings, the seed
helper Pod (with --with-helper) and the Deployment. With --dashboard, the
dashboard's Service and Deployment are written too, in the same order. With
--tracker, trackerd's Service and Deployment follow the same way; the render
names the Secret holding its DSN and never reads the DSN. With --tracker-backup
too, the nightly dump's claim and CronJob follow them, and the render names the
image the dump runs in. The dump's reader Pod, which mounts the claim read-only
for a copy-out, is written last and is not applied with the rest. With
--tracker-backup-host-path the dumps land in a host directory and no reader Pod
is written.

With --include-static the render writes the static control-cluster set too:
the admission policies, the priority classes and the Roles and bindings beside
them, right after the ServiceAccount, the cluster-scoped documents first. Each
static document is written as the bytes deploy/k8s reviewed, a static Secret
among them included: it holds no data and the cluster fills it in.

The render's own Secret documents are not written. The command prints, for each
Secret the Deployment mounts, one kubectl line that creates it from the
operator's existing file, so no agent reads a secret. No file is opened to print
those lines. The one exception is the bd gateway token Secrets: the daemon's,
which --daemon-bd-gateway-url mounts, and the gateway's own, which
--bd-gateway-token-secret names. The operator creates them, and the command
prints a note in place of a line.

When the values file names a bd image (the bd key gt update images --bd writes),
the render also writes the bd gateway: its Deployment, Service and workspace claim.
It points the daemon and, with --dashboard, the dashboard at the gateway's
in-cluster Service, http://bd-gateway.<namespace>.svc:7440, unless
--daemon-bd-gateway-url or --bd-gateway-url names another URL. A rehearsal renders
no gateway, and takes no default URL. The update Job takes its gateway URL from the
daemon's BD_GATEWAY_URL.

The image values file is read from under --dir, where imagevalues places it
(--dir defaults to <town>/gastown, the town's own checkout); a missing file is
refused, since a render needs a digest. A live render also
writes that pair to the town's own values file, where the pair-ready check
reads the running commit, and prints the one kubectl line that copies it into
the daemon pod's town copy. The line is printed, never run. A rehearsal writes
no values file. --cpu and --memory are required: no source records a measured
share. A live render also reads the derived hm config the compose write leaves
under the town root, and refuses when it is absent: the pod's hm would read its
defaults, which name its own loopback, so run gt daemon compose write first.

--cluster gt-sbx names the gt-sbx sandbox cluster instead of the control cluster.
Its inputs are --sbx-manifests, --sbx-chart, --sbx-values and --helm; the control
render does not read them.

Examples:
  gt town cluster render --dir ~/gt/gastown --out ./manifests \
    --cpu 4 --memory 8Gi --host-gateway 192.168.64.1 \
    --proxy-image registry.example/gastown/proxy@sha256:<digest> \
    --confirm-container-stopped
  gt town cluster render --dir ~/gt/gastown --out ./rehearsal --rehearsal \
    --namespace gt-rehearsal --cpu 1 --memory 2Gi`,
	Args: cobra.NoArgs,
	RunE: runTownClusterRender,
}

// clusterRenderFlags are the flags of `gt town cluster render`.
type clusterRenderFlags struct {
	dir                string
	out                string
	namespace          string
	rehearsal          bool
	cpu                string
	cpuRequest         string
	memory             string
	hostGateway        string
	confirmStopped     bool
	withHelper         bool
	proxyImage         string
	gatewayProxyCPU    string // the gateway relay's CPU share, requests equal limits; empty renders the deploy default
	registryProxyCPU   string // the registry relay's CPU share, requests equal limits; empty renders the deploy default
	polecatImage       string
	peopleEaterImage   string
	configDir          string
	openShellConfigDir string
	forgeHost          string
	doltBackupHostPath string
	// townStateBackupHostPath is the host directory the pod mounts at the same
	// path: read-write in a live render and read-only in a rehearsal, which reads
	// the archives it restores. Empty mounts nothing.
	townStateBackupHostPath string
	// The cloud reports and releases host directories the pod mounts read-only, empty by default.
	cloudReportsHostPath  string
	cloudReleasesHostPath string
	// mountedSecrets names the optional daemon Secrets the render mounts when it
	// is given, by the names resolveSecretMounts takes (hm-config,
	// deepseek-balance-key, cloud-check-key and smtp-password).
	mountedSecrets []string
	// mountedSecretsGiven is whether --mounted-secrets was named at all, so an
	// explicit empty list stays apart from a flag that was never given: a given
	// list mounts exactly its names and probes none, and an unset flag probes the
	// host as it always has.
	mountedSecretsGiven bool
	dashboard           bool
	// dashboardClaudeDir and daemonClaudeDir are the retired Mac-directory
	// mounts. The flags stay registered so naming one is refused with the rows
	// that replaced it, never read as an unknown flag; validate refuses either
	// value and nothing copies it into Values.
	dashboardClaudeDir string
	bdGatewayURL       string
	// bdGatewayTokenSecret names the Secret the bd gateway's tokens are read from;
	// empty means defaultBdGatewayTokenSecret.
	bdGatewayTokenSecret string
	// bdGatewayDoltCredentialSecret names the Secret that holds the gateway's Dolt
	// credential; empty mounts none. The render names it and never reads it.
	bdGatewayDoltCredentialSecret string
	// bdGatewayDoltSQLCredentialSecret names the Secret whose credentials key holds the
	// Dolt user and password the gateway runs the sql verb as; empty names none. The
	// render names it and never creates or reads it.
	bdGatewayDoltSQLCredentialSecret string
	// bdGatewayRequireDoltSQLCredential makes a sql call refuse when no credential is
	// configured; off until the Dolt account exists.
	bdGatewayRequireDoltSQLCredential bool
	// bdGatewayReservedActorsSecret names the Secret whose reserved-actors.json the
	// gateway reads; empty names none. The render names it and never reads it.
	bdGatewayReservedActorsSecret string
	// bdGatewayTrackerTokenSecret names the Secret that holds the gateway's tracker
	// token; empty renders the gateway with no tracker token. The render names it
	// and never reads it.
	bdGatewayTrackerTokenSecret string
	// bdGatewayMaxConcurrent is the bd gateway's concurrency cap across all its pods,
	// written as --max-concurrent with a values file's bd image; each pod runs its
	// share of the total, and zero means the gateway's own default of 8 in total.
	bdGatewayMaxConcurrent int
	// bdGatewayHeapProfileBytes is the heap in use, in bytes, at which the bd
	// gateway writes a heap profile into its call log directory, written as
	// --heap-profile-bytes; zero, the default, leaves the flag off.
	bdGatewayHeapProfileBytes int
	// bdGatewayCPURequest is the bd gateway container's CPU request, written as its
	// requests.cpu. The flag defaults it to 1 core; an explicit empty value renders
	// no request, and the gateway carries no limit either way.
	bdGatewayCPURequest string
	// bdGatewayMemoryRequest and bdGatewayMemoryLimit are the gateway container's
	// requests.memory and limits.memory; bdGatewayGoMemLimit is its GOMEMLIMIT. Empty renders none.
	bdGatewayMemoryRequest string
	bdGatewayMemoryLimit   string
	bdGatewayGoMemLimit    string
	// bdGatewayChildMemoryLimit is each bd child's GOMEMLIMIT; empty sets none.
	bdGatewayChildMemoryLimit string
	// dashboardCPURequest is the dashboard container's CPU request, written as its
	// requests.cpu with no limit; empty renders no request, as the dashboard did before.
	dashboardCPURequest string
	// dashboardMemoryRequest is the dashboard container's memory request, written
	// as its requests.memory with no limit; empty renders no request.
	dashboardMemoryRequest string
	daemonClaudeDir        string
	tracker                bool
	trackerDSNSecret       string
	trackerBackup          bool
	trackerBackupImage     string
	daemonBdGatewayURL     string

	// trackerBackupHostPath is the host directory the dump pod mounts in place
	// of the tracker-backup claim; empty mounts the claim and writes the reader.
	trackerBackupHostPath string
	// noDaemonTrackerURL keeps TRACKER_URL off the daemon container while trackerd
	// renders; it needs tracker.
	noDaemonTrackerURL bool
	// daemonTrackerTokenSecret names the Secret whose token key every container that
	// carries TRACKER_URL presents to trackerd; empty renders no token. The render
	// names it and never reads it.
	daemonTrackerTokenSecret string
	// daemonBdGatewayURLSet is whether the flag was named at all, so an empty value
	// is refused rather than read as absent.
	daemonBdGatewayURLSet bool
	// bdGatewayServicePolicyApplied is the operator's statement that
	// deploy/k8s/bd-gateway-service-admission.yaml is applied. The render cannot
	// verify the cluster, so a bd-image render refuses a push URL without it.
	bdGatewayServicePolicyApplied bool
	// bdGatewayReplicas is the gateway Deployment's replica count, written with a
	// values file's bd image; zero reads as one, as Values.BdGatewayReplicas does.
	bdGatewayReplicas int
	// includeStatic renders the static control-cluster set with the daemon's
	// desired set. The record carries it, so a replay renders the same set.
	includeStatic bool
	// cluster is the cluster the render is for: clusterControl by default, or
	// clusterSbx, which runs runSbxRender instead of the control render.
	cluster string
	// sbxManifests, sbxChart and sbxValues are the gt-sbx render's inputs: the
	// pinned agent-sandbox manifest, the pulled chart directory and the values
	// file. They belong to clusterSbx only.
	sbxManifests string
	sbxChart     string
	sbxValues    string
	// helm is the helm binary the gt-sbx render runs; empty and "helm" both mean
	// helm on PATH. It belongs to clusterSbx only.
	helm string
}

// clusterControl and clusterSbx are the values --cluster takes: the control
// cluster the daemon runs on, and the gt-sbx sandbox cluster.
const (
	clusterControl = "control"
	clusterSbx     = "gt-sbx"
)

// peopleEaterSecretName is the Secret the people-eater Deployment mounts and the deployer-secret-names Role names.
const peopleEaterSecretName = "people-eater" //nolint:gosec // a Secret name, not a credential

// peopleEaterDocuments is the namespace and objects the recorded image renders, built
// once for the render and the drift compare so the two cannot differ.
func peopleEaterDocuments(f clusterRenderFlags) (string, []k8speopleeater.Object, error) {
	namespace := f.namespace
	if namespace == "" {
		namespace = k8sdaemon.DefaultNamespace
	}
	pe := k8speopleeater.Config{Namespace: namespace, Image: f.peopleEaterImage, SecretName: peopleEaterSecretName, ClaimName: "people-eater-data"}
	if err := pe.Validate(); err != nil {
		return "", nil, err
	}
	return namespace, k8speopleeater.Documents(pe, "1Gi", k8sdaemon.DefaultStorageClass), nil
}

var clusterRender clusterRenderFlags

// defaultBdGatewayTokenSecret is the Secret the bd gateway reads its tokens from
// when --bd-gateway-token-secret is not given.
const defaultBdGatewayTokenSecret = "bd-gateway-tokens" //nolint:gosec // a Secret name, not a credential

// defaultBdGatewayMaxConcurrent is the bd gateway's concurrency cap across its pods
// when --bd-gateway-max-concurrent is not given: 8, below the about 12 simultaneous
// new connections the path from the gateway's VM to the host's Dolt admits, since
// each bd process opens its own.
const defaultBdGatewayMaxConcurrent = 8

// defaultBdGatewayReplicas is the bd gateway's replica count when --bd-gateway-replicas
// is not given: one, the count a render keeps until an operator sets two.
const defaultBdGatewayReplicas = 1

// clusterRenderRecordOptions are the two flags that tie a run to the recorded-flags
// file. They are not fields of clusterRenderFlags because that struct's every
// field is recorded in the file, and these two describe the file itself.
type clusterRenderRecordOptions struct {
	record bool
	use    bool
	// named reports whether the operator gave a flag on the command line, which
	// wins over its recorded value; nil means nothing was named.
	named func(flag string) bool
}

var clusterRenderRecord clusterRenderRecordOptions

// clusterRenderDeps is what the render takes from the host: the town it runs in,
// the environment the pod carries, the reads of the repo's files, the defaults
// the config directories come from, and the steps that write the manifests. It
// carries the recorded-flags options for the same reason, so a replay needs no
// package state to test. A test supplies its own, so no unit test reads the live
// town or fails a real write to find out what the render does then.
type clusterRenderDeps struct {
	findTown                 func() (string, error)
	containerEnv             func(townRoot string) (map[string]string, error)
	readFile                 func(path string) ([]byte, error)
	lstat                    func(path string) (fs.FileInfo, error)
	stat                     func(path string) (fs.FileInfo, error)
	getenv                   func(key string) string
	userHome                 func() (string, error)
	build                    func(k8sdaemon.Values) (k8sdaemon.Manifests, error)
	render                   func(io.Writer, k8sdaemon.Manifests) error
	buildHelper              func(k8sdaemon.Values) (k8sdaemon.Helper, error)
	buildTrackerBackupReader func(k8sdaemon.Values) (k8sdaemon.TrackerBackupReader, error)
	// renderSbx composes the gt-sbx desired set; the host's is sbx.Render. It
	// is taken from here so a test answers it without the pinned agent-sandbox
	// manifest, whose bytes sbx.Render refuses below its release digest.
	renderSbx func(context.Context, sbx.Inputs) (sbx.Set, error)
	// runHelm runs the helm binary the gt-sbx render names, so a test answers it
	// without a helm binary on PATH.
	runHelm    func(ctx context.Context, name string, args ...string) ([]byte, error)
	encode     func(io.Writer, any) error
	mkdirAll   func(path string) error
	writeFile  func(path string, data []byte) error
	saveRecord func(path string, f clusterRenderFlags) error
	// recordPathFor is the recorded-flags path of the cluster a run names. Nil is
	// renderFlagsPathFor; a test plants a failure the known cluster cannot raise.
	recordPathFor func(root, cluster string) (string, error)
	record        clusterRenderRecordOptions
	out           io.Writer
	// writeTownValues writes the town's running values file, the one the pair-ready
	// check reads. A caller that must not settle a running pair replaces it.
	writeTownValues func(path string, v imagevalues.Values) error
	// reviewedStatic reads the static set deploy/k8s reviews, the set the plan's
	// Secret guard compares the render's static set against. Nil reads k8s.Static;
	// a test supplies a failing read to drive the guard's refusal of a set it
	// cannot read, since the embedded FS has no failing seam of its own.
	reviewedStatic func() ([]k8s.StaticObject, error)
	// runners returns the forgejo runner plan files the plan lists; nil reads them
	// with planRunnerFiles. A test supplies a failing one.
	runners func() ([]planRunnerFile, error)
	// embeddedSecretsManifestOnMissing is whether a --dir with no
	// deploy/daemon/secrets.yaml renders the manifest deploy/daemon embeds
	// instead of refusing. Only `gt town cluster render` sets it: a roll or a
	// drift compare must not apply or compare a manifest the checkout does not
	// hold, so every other caller leaves it false.
	embeddedSecretsManifestOnMissing bool
}

// realClusterRenderDeps is the host's. The environment is the one the compose
// writer renders into its ComposeSpec.Env, read through the same function.
func realClusterRenderDeps(out io.Writer) clusterRenderDeps {
	return clusterRenderDeps{
		findTown:                 workspace.FindFromCwdOrError,
		containerEnv:             realDaemonComposeDeps(out).containerEnv,
		readFile:                 os.ReadFile,
		lstat:                    os.Lstat,
		stat:                     os.Stat,
		getenv:                   os.Getenv,
		userHome:                 os.UserHomeDir,
		build:                    k8sdaemon.Build,
		render:                   k8sdaemon.Render,
		buildHelper:              k8sdaemon.BuildHelper,
		buildTrackerBackupReader: k8sdaemon.BuildTrackerBackupReader,
		renderSbx:                sbx.Render,
		runHelm:                  execHelm,
		encode:                   k8sdaemon.YAML,
		mkdirAll:                 func(path string) error { return os.MkdirAll(path, 0o755) },
		writeTownValues:          imagevalues.Write,
		writeFile: func(path string, data []byte) error {
			return os.WriteFile(path, data, 0o644) //nolint:gosec // manifests hold no secret; the operator reads them
		},
		saveRecord: saveRenderFlags,
		out:        out,
	}
}

func init() {
	townClusterRenderCmd.Flags().StringVar(&clusterRender.dir, "dir", "",
		"the repo directory holding the image values file (see imagevalues) and deploy/daemon/secrets.yaml (default <town>/gastown, the town's own checkout)")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.out, "out", "",
		"the directory the manifests are written to; it must be empty or absent (required)")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.namespace, "namespace", "",
		"the namespace every object lands in; the default when empty. A rehearsal must name one")
	townClusterRenderCmd.Flags().BoolVar(&clusterRender.rehearsal, "rehearsal", false,
		"render the rehearsal pod, which runs beside the live container: no promote key, no sweep binding")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.cpu, "cpu", "",
		"the container's CPU share, requests equal limits (required)")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.cpuRequest, "cpu-request", "",
		"the daemon container's CPU request, whole cores or millicores such as 1 or 500m, at most --cpu; empty keeps the request equal to --cpu")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.memory, "memory", "",
		"the container's memory share, requests equal limits (required)")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.hostGateway, "host-gateway", "",
		"the IPv4 address the control cluster's nodes reach the host at; the live pod maps the Dolt host to it")
	townClusterRenderCmd.Flags().BoolVar(&clusterRender.confirmStopped, "confirm-container-stopped", false,
		"acknowledge that the Docker Desktop container is stopped; a live render is refused without it")
	townClusterRenderCmd.Flags().BoolVar(&clusterRender.withHelper, "with-helper", false,
		"also write the seed helper Pod, applied before the Deployment")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.proxyImage, "proxy-image", "",
		"the socat relay image by digest (repo@sha256:<64 hex>); set, the live pod runs the registry and gateway relays")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.gatewayProxyCPU, "gateway-proxy-cpu", "",
		"the gateway-proxy relay's CPU share, requests equal limits; empty renders the deploy package's default of 250m, and a value that is not whole cores or millicores is refused")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.registryProxyCPU, "registry-proxy-cpu", "",
		"the registry-proxy relay's CPU share, requests equal limits; empty renders the deploy package's default of 100m, and a value that is not whole cores or millicores is refused")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.polecatImage, "polecat-image", "",
		"the polecat image by digest (repo@sha256:<64 hex>); set, the pod template carries it as the gastown.dev/polecat-image annotation and a read-only file")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.peopleEaterImage, "people-eater-image", "",
		"the people-eater service image by digest (repo@sha256:<64 hex>); set, the render writes its claim, Service, NetworkPolicy and Deployment; empty renders none, and the control cluster only")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.configDir, "config-dir", "",
		"the town's config directory the operator's secret files are in, an absolute path (default $XDG_CONFIG_HOME/gt or ~/.config/gt)")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.openShellConfigDir, "openshell-config-dir", "",
		"the operator's openshell config directory, an absolute path (default $XDG_CONFIG_HOME/openshell or ~/.config/openshell)")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.forgeHost, config.ForgeHostFlag, "",
		"the forge's host:port the pod's git asks for a credential (required for a live render, the flag `gt daemon compose write` takes); a rehearsal takes none")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.doltBackupHostPath, "dolt-backup-host-path", "",
		"the host directory the live pod mounts at the Dolt backup path, read-write, in place of the dolt-backup claim; it must be "+k8sdaemon.DoltBackupPath+" (a live render only)")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.townStateBackupHostPath, "town-state-backup-host-path", "",
		"the host directory the pod mounts at the same path to keep the town-state backups, read-write in a live render and read-only in a rehearsal; empty mounts nothing")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.cloudReportsHostPath, "cloud-reports-host-path", "",
		"the host directory the cloud patrol writes its reports to, mounted read-only at the same path in the pod; empty mounts nothing, and the cloud step reads the Postgres source")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.cloudReleasesHostPath, "cloud-releases-host-path", "",
		"the host directory the release bot writes its ledger to, mounted read-only at the same path in the pod; empty mounts nothing, and the cloud step reads the Postgres source")
	townClusterRenderCmd.Flags().StringSliceVar(&clusterRender.mountedSecrets, "mounted-secrets", nil,
		"the optional daemon Secrets to mount, a comma list of "+secretMountHMConfig+", "+secretMountDeepSeek+", "+secretMountCloudCheck+" and "+secretMountSMTPPassword+"; given, the render mounts exactly these names and probes no host file, and an explicit empty list mounts none; unset, the render probes the host as before; a given list is for a live render, since a rehearsal mounts none of the four")
	townClusterRenderCmd.Flags().BoolVar(&clusterRender.dashboard, "dashboard", false,
		"also write the dashboard's Service and Deployment beside the daemon's; the secrets manifest must name "+k8sdaemon.ViewerTokenFile+" (a live render only)")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.dashboardClaudeDir, "dashboard-claude-dir", "",
		"retired: the dashboard reads cost_samples and usage_records rows, so it mounts no Mac directory; naming it is refused")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.bdGatewayURL, "bd-gateway-url", "",
		"the bd gateway's base URL, http or https with a host, for the dashboard's bd forwarder: the dashboard carries BD_GATEWAY_URL and BD_GATEWAY_TOKEN_FILE and mounts the "+k8sdaemon.BdGatewayDashboardSecretName+" Secret read-only; the render names the Secret and never creates it; it needs --dashboard")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.daemonClaudeDir, "daemon-claude-dir", "",
		"retired: the daemon reads cost_samples and usage_records rows, so it mounts no Mac directory; naming it is refused")
	townClusterRenderCmd.Flags().BoolVar(&clusterRender.tracker, "tracker", false,
		"also write trackerd's Service and Deployment beside the daemon's; it needs --tracker-dsn-secret and --proxy-image (a live render only)")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.trackerDSNSecret, "tracker-dsn-secret", "",
		"the name of the Secret whose dsn key holds the tracker's connection string; the render prints the name and never reads the DSN; it needs --tracker")
	townClusterRenderCmd.Flags().BoolVar(&clusterRender.noDaemonTrackerURL, "no-daemon-tracker-url", false,
		"the daemon container carries no TRACKER_URL although trackerd renders; needs --tracker")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.daemonTrackerTokenSecret, "daemon-tracker-token-secret", "",
		"the Secret that holds the daemon's tracker token, copied into every container that carries TRACKER_URL at 0600 for it to present to trackerd; the render names it and never creates or reads it; it needs --tracker, and --no-daemon-tracker-url refuses it")

	townClusterRenderCmd.Flags().BoolVar(&clusterRender.trackerBackup, "tracker-backup", false,
		"also write the nightly tracker dump beside trackerd: the tracker-backup claim and its CronJob, after trackerd's Deployment; it needs --tracker and --tracker-backup-image")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.trackerBackupImage, "tracker-backup-image", "",
		"the postgres image the nightly dump runs in, by digest; its pg_dump must match the server's major version; it needs --tracker-backup")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.trackerBackupHostPath, "tracker-backup-host-path", "",
		"the host directory the dump pod mounts at "+k8sdaemon.TrackerBackupPath+" in place of the tracker-backup claim, so no reader Pod renders; it needs --tracker-backup, a live render only, and must be an absolute path")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.daemonBdGatewayURL, "daemon-bd-gateway-url", "",
		"the bd gateway's base URL, http or https with a host, for the daemon's bd forwarder; the render names the "+k8sdaemon.BdGatewayDaemonSecretName+" Secret and never creates it; a live render only; without it, a values file with a bd image points the daemon at the in-cluster gateway")
	townClusterRenderCmd.Flags().BoolVar(&clusterRender.bdGatewayServicePolicyApplied, "bd-gateway-service-policy-applied", false,
		"the operator's statement that "+k8sdaemon.BdGatewayServicePolicyFile+" is applied to the cluster; a values file with a bd image points the daemon and the dashboard at the push Service, and the render refuses those push URLs until this is set, since the bearer token travels in plain http to a Service name that policy guards")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.bdGatewayTokenSecret, "bd-gateway-token-secret", "",
		"the Secret the bd gateway reads its tokens from, mounted whole in the gateway (default "+defaultBdGatewayTokenSecret+"); the render names it and never creates it; it is read only when the values file names a bd image")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.bdGatewayDoltCredentialSecret, "bd-gateway-dolt-credential-secret", "",
		"the Secret that holds the bd gateway's Dolt credential, mounted in the gateway; the render names it and never creates or reads it; a rehearsal and a values file with no bd image refuse it")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.bdGatewayDoltSQLCredentialSecret, "bd-gateway-dolt-sql-credential-secret", "",
		"the Secret whose credentials key holds the Dolt user and password the bd gateway runs the sql verb as, mounted in the gateway; the render names it and never creates or reads it")
	townClusterRenderCmd.Flags().BoolVar(&clusterRender.bdGatewayRequireDoltSQLCredential, "bd-gateway-require-dolt-sql-credential", false,
		"the requirement that makes a sql call refuse when no Dolt credential is configured; leave it off until the Dolt account exists")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.bdGatewayReservedActorsSecret, "bd-gateway-reserved-actors-secret", "",
		"the Secret whose reserved-actors.json the bd gateway reads, the actors reserved to the operator; the render names it and never creates or reads it; empty names none")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.bdGatewayTrackerTokenSecret, "bd-gateway-tracker-token-secret", "",
		"the Secret that holds the bd gateway's tracker token, copied into the gateway at 0600 for its shim to present to trackerd; the render names it and never creates or reads it; it needs --tracker, and a values file with no bd image refuses it")
	townClusterRenderCmd.Flags().IntVar(&clusterRender.bdGatewayMaxConcurrent, "bd-gateway-max-concurrent", defaultBdGatewayMaxConcurrent,
		"the most bd processes all the gateway's pods run at once, a positive total, or zero for the gateway's own default of 8 in total; each pod runs the total divided by --bd-gateway-replicas, rounded up; a rehearsal renders no gateway, so the cap reaches only a live render; a negative cap is refused")
	townClusterRenderCmd.Flags().IntVar(&clusterRender.bdGatewayHeapProfileBytes, "bd-gateway-heap-profile-bytes", 0,
		"the heap in use, in bytes, at which the bd gateway writes a heap profile into its call log directory; zero, the default, leaves --heap-profile-bytes off so no profile is written; a live render with a bd image passes it to Values.BdGatewayHeapProfileBytes, which refuses a negative value")
	townClusterRenderCmd.Flags().IntVar(&clusterRender.bdGatewayReplicas, "bd-gateway-replicas", defaultBdGatewayReplicas,
		"the bd gateway's pod count, one or two; two pods serve from one Service and share its claims, one serving while the other rolls (gt-yz0s8v); a rehearsal renders no gateway, so the count reaches only a live render; a count below zero or above two is refused")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.bdGatewayCPURequest, "bd-gateway-cpu-request", "1",
		"the bd gateway container's CPU request, whole cores or millicores such as 4 or 500m, with no CPU limit so the gateway is Burstable and not throttled under contention; defaults to 1, an explicit empty value renders no request; a value that is not whole cores or millicores is refused")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.bdGatewayMemoryRequest, "bd-gateway-memory-request", "",
		"the bd gateway container's memory request, a quantity such as 2Gi or 512Mi; empty, the default, renders no request; a value the quantity grammar does not read is refused")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.bdGatewayMemoryLimit, "bd-gateway-memory-limit", "",
		"the bd gateway container's memory limit, a quantity such as 8Gi; empty, the default, renders no limit; a limit below --bd-gateway-memory-request is refused")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.bdGatewayGoMemLimit, "bd-gateway-gomemlimit", "",
		"the bd gateway's GOMEMLIMIT, such as 7GiB, under the memory limit so the Go collector acts before the kill; empty, the default, sets none; a value the grammar does not read, or one at or above the limit, is refused")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.bdGatewayChildMemoryLimit, "bd-gateway-child-memory-limit", "",
		"the GOMEMLIMIT each bd child of the gateway runs under, a number with an optional B, KiB, MiB, GiB or TiB suffix; empty, the default, sets none; a malformed value, or one at or above --bd-gateway-memory-limit, is refused")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.dashboardCPURequest, "dashboard-cpu-request", "",
		"the dashboard container's CPU request, whole cores or millicores such as 2 or 100m, with no CPU limit so the dashboard is Burstable; empty, the default, renders no request; a value that is not whole cores or millicores is refused")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.dashboardMemoryRequest, "dashboard-memory-request", "",
		"the dashboard container's memory request, a quantity such as 512Mi, with no memory limit; empty, the default, renders no request; a value the quantity grammar does not read is refused")
	townClusterRenderCmd.Flags().BoolVar(&clusterRender.includeStatic, "include-static", false,
		"also write the static control-cluster manifests deploy/k8s embeds, after the ServiceAccount, so one command writes one desired set; a static Secret is written as its reviewed document and gets no create line")
	townClusterRenderCmd.Flags().BoolVar(&clusterRenderRecord.record, "record-flags", false,
		"write the flags this run used to the town's recorded-flags file, so a later render replays them with --use-recorded; dir and out are saved empty, since both name places on the machine that ran the render; a live render only")
	townClusterRenderCmd.Flags().BoolVar(&clusterRenderRecord.use, "use-recorded", false,
		"take the flags recorded under the town root as this run's defaults; a flag named on the command line wins over its recorded value, and a run with nothing recorded is refused")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.cluster, "cluster", clusterControl,
		"the cluster the render is for: "+clusterControl+", the default, or "+clusterSbx+" for the gt-sbx sandbox cluster; the --sbx-* and --helm flags are for "+clusterSbx+" only")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.sbxManifests, "sbx-manifests", "",
		"the pinned agent-sandbox manifest the "+clusterSbx+" render reads; for --cluster "+clusterSbx+" only")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.sbxChart, "sbx-chart", "",
		"the pulled chart directory the "+clusterSbx+" render templates; for --cluster "+clusterSbx+" only")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.sbxValues, "sbx-values", "",
		"the values file the "+clusterSbx+" render templates the chart with; for --cluster "+clusterSbx+" only")
	townClusterRenderCmd.Flags().StringVar(&clusterRender.helm, "helm", "helm",
		"the helm binary the "+clusterSbx+" render runs; for --cluster "+clusterSbx+" only")

	townClusterCmd.AddCommand(townClusterRenderCmd)
	townCmd.AddCommand(townClusterCmd)
}

func runTownClusterRender(cmd *cobra.Command, _ []string) error {
	clusterRender.daemonBdGatewayURLSet = cmd.Flags().Changed("daemon-bd-gateway-url")
	clusterRender.mountedSecretsGiven = cmd.Flags().Changed("mounted-secrets")
	d := realClusterRenderDeps(cmd.OutOrStdout())
	// The embedded fallback belongs to this command alone: a roll or a drift
	// compare reads the same values, and neither may use a manifest the
	// checkout does not hold.
	d.embeddedSecretsManifestOnMissing = true
	// A recorded value is a default: the parsed flag set answers which flags the
	// operator gave, and those win over the file.
	d.record = clusterRenderRecord
	d.record.named = cmd.Flags().Changed
	return runClusterRender(d, clusterRender)
}

// xdgConfigSubdir is the directory sub lives in under the XDG config home, which
// is $XDG_CONFIG_HOME when it is set, else ~/.config.
func xdgConfigSubdir(sub string, getenv func(string) string, home func() (string, error)) (string, error) {
	if base := getenv("XDG_CONFIG_HOME"); base != "" {
		return filepath.Join(base, sub), nil
	}
	dir, err := home()
	if err != nil {
		return "", fmt.Errorf("HOME cannot be found, so the default ~/.config/%s cannot be read; pass the directory's absolute path: %w", sub, err)
	}
	return filepath.Join(dir, ".config", sub), nil
}

// validate refuses the flags a render cannot do without, before anything is
// read or written.
func (f clusterRenderFlags) validate() error {
	switch {
	// The two Mac-directory mounts are retired, so their flags are refused here,
	// ahead of every other check: the operator hears why the flag is gone rather
	// than the next flag's error. Each message names the rows that replaced the
	// mount.
	case f.dashboardClaudeDir != "":
		return errors.New("--dashboard-claude-dir is retired: the dashboard reads cost_samples and usage_records rows, so it mounts no Mac directory; drop the flag")
	case f.daemonClaudeDir != "":
		return errors.New("--daemon-claude-dir is retired: the daemon reads cost_samples and usage_records rows, so it mounts no Mac directory; drop the flag")
	case strings.TrimSpace(f.out) == "":
		return errors.New("--out is required: name the directory the manifests are written to, empty or absent")
	case strings.TrimSpace(f.cpu) == "":
		return errors.New("--cpu is required: no source records a measured share, so the render takes no default")
	case strings.TrimSpace(f.memory) == "":
		return errors.New("--memory is required: no source records a measured share, so the render takes no default")
	case !f.rehearsal && !f.confirmStopped:
		return errors.New("a live render needs --confirm-container-stopped: the Docker Desktop container owns the town until it is stopped, and only one of it and the pod may own the town")
	case !f.rehearsal && strings.TrimSpace(f.forgeHost) == "":
		return fmt.Errorf("--%s is required for a live render: the pod's git has no credential helper without it, and every Forgejo call fails (the live compose command passes the same flag)", config.ForgeHostFlag)
	case f.rehearsal && strings.TrimSpace(f.forgeHost) != "":
		return fmt.Errorf("--%s is for a live render: a rehearsal mounts only the read-only viewer token and carries no forge host", config.ForgeHostFlag)
	case f.rehearsal && f.doltBackupHostPath != "":
		return errors.New("--dolt-backup-host-path is for a live render: a rehearsal mounts the dolt-backup claim read-only and never owns the live backups")
	case f.doltBackupHostPath != "" && !filepath.IsAbs(f.doltBackupHostPath):
		return fmt.Errorf("--dolt-backup-host-path %q must be an absolute path", f.doltBackupHostPath)
	case f.doltBackupHostPath != "" && f.doltBackupHostPath != k8sdaemon.DoltBackupPath:
		return fmt.Errorf("--dolt-backup-host-path %q: want %q, the host directory the Dolt container writes its backups to", f.doltBackupHostPath, k8sdaemon.DoltBackupPath)
	case f.rehearsal && f.dashboard:
		return errors.New("--dashboard is for a live render: a rehearsal renders no dashboard, so drop --rehearsal or --dashboard")
	case f.bdGatewayURL != "" && strings.TrimSpace(f.bdGatewayURL) == "":
		return errors.New("--bd-gateway-url is empty: name the bd gateway's URL, or drop the flag")
	case f.bdGatewayURL != "" && !f.dashboard:
		return errors.New("--bd-gateway-url is for the dashboard: name --dashboard with it, or drop the flag")
	case (f.daemonBdGatewayURLSet || f.daemonBdGatewayURL != "") && strings.TrimSpace(f.daemonBdGatewayURL) == "":
		// Checked here, before any write; the URL's shape is checked by the
		// Build call, which names Values.DaemonBdGatewayURL and never echoes it.
		return errors.New("--daemon-bd-gateway-url is empty: name the bd gateway's URL, or drop the flag")
	case f.bdGatewayMaxConcurrent < 0:
		return fmt.Errorf("--bd-gateway-max-concurrent %d is negative: name a positive cap, or zero for the gateway's own default", f.bdGatewayMaxConcurrent)
	case f.bdGatewayReplicas < 0 || f.bdGatewayReplicas > k8sdaemon.BdGatewayMaxReplicas:
		return fmt.Errorf("--bd-gateway-replicas %d: want one or two, the most pods the gateway runs; zero reads as one", f.bdGatewayReplicas)
	case f.rehearsal && f.bdGatewayDoltCredentialSecret != "":
		return errors.New("--bd-gateway-dolt-credential-secret is for a live render: a rehearsal renders no gateway and mounts no Dolt credential, so drop --rehearsal or the flag")
	case f.bdGatewayDoltCredentialSecret != "" && strings.TrimSpace(f.bdGatewayDoltCredentialSecret) == "":
		return errors.New("--bd-gateway-dolt-credential-secret is empty: name the Secret, or drop the flag")
	case f.rehearsal && f.bdGatewayReservedActorsSecret != "":
		return errors.New("--bd-gateway-reserved-actors-secret is for a live render: a rehearsal renders no gateway and mounts no reserved-actors list, so drop --rehearsal or the flag")
	case f.bdGatewayReservedActorsSecret != "" && strings.TrimSpace(f.bdGatewayReservedActorsSecret) == "":
		return errors.New("--bd-gateway-reserved-actors-secret is empty: name the Secret, or drop the flag")
	case f.rehearsal && f.bdGatewayDoltSQLCredentialSecret != "":
		return errors.New("--bd-gateway-dolt-sql-credential-secret is for a live render: a rehearsal renders no gateway and mounts no sql credential, so drop --rehearsal or the flag")
	case f.bdGatewayDoltSQLCredentialSecret != "" && strings.TrimSpace(f.bdGatewayDoltSQLCredentialSecret) == "":
		return errors.New("--bd-gateway-dolt-sql-credential-secret is empty: name the Secret, or drop the flag")
	case f.rehearsal && f.bdGatewayRequireDoltSQLCredential:
		return errors.New("--bd-gateway-require-dolt-sql-credential is for a live render: a rehearsal renders no gateway and runs no sql verb to require a credential for, so drop --rehearsal or the flag")
	case f.bdGatewayRequireDoltSQLCredential && strings.TrimSpace(f.bdGatewayDoltSQLCredentialSecret) == "":
		return errors.New("--bd-gateway-require-dolt-sql-credential needs --bd-gateway-dolt-sql-credential-secret: the requirement names no Secret, so name the Secret with it, or drop the flag")
	case f.rehearsal && f.bdGatewayTrackerTokenSecret != "":
		return errors.New("--bd-gateway-tracker-token-secret is for a live render: a rehearsal renders no gateway and carries no tracker token, so drop --rehearsal or the flag")
	case f.bdGatewayTrackerTokenSecret != "" && !f.tracker:
		return errors.New("--bd-gateway-tracker-token-secret needs --tracker: the gateway's shim reaches trackerd, which renders only with --tracker, so name --tracker with it, or drop the flag")
	case f.bdGatewayTrackerTokenSecret != "" && strings.TrimSpace(f.bdGatewayTrackerTokenSecret) == "":
		return errors.New("--bd-gateway-tracker-token-secret is empty: name the Secret, or drop the flag")
	case f.rehearsal && f.daemonTrackerTokenSecret != "":
		return errors.New("--daemon-tracker-token-secret is for a live render: a rehearsal carries no tracker, so the token would ride on no TRACKER_URL; drop --rehearsal or the flag")
	case f.daemonTrackerTokenSecret != "" && !f.tracker:
		return errors.New("--daemon-tracker-token-secret needs --tracker: the token rides on TRACKER_URL, which renders only with --tracker, so name --tracker with it, or drop the flag")
	case f.daemonTrackerTokenSecret != "" && f.noDaemonTrackerURL:
		return errors.New("--daemon-tracker-token-secret is set with --no-daemon-tracker-url: the token rides on TRACKER_URL, which that flag keeps off the daemon; drop --no-daemon-tracker-url or the flag")
	case f.daemonTrackerTokenSecret != "" && strings.TrimSpace(f.daemonTrackerTokenSecret) == "":
		return errors.New("--daemon-tracker-token-secret is empty: name the Secret, or drop the flag")
	case f.rehearsal && strings.TrimSpace(f.trackerBackupHostPath) != "":
		return errors.New("--tracker-backup-host-path is for a live render: a rehearsal writes no tracker dump to a host directory")
	case f.trackerBackupHostPath != "" && strings.TrimSpace(f.trackerBackupHostPath) == "":
		return errors.New("--tracker-backup-host-path is empty: name the host directory, or drop the flag")
	case strings.TrimSpace(f.trackerBackupHostPath) != "" && !f.trackerBackup:
		return errors.New("--tracker-backup-host-path needs --tracker-backup: the host directory receives the nightly dump, so name --tracker-backup with it, or drop the flag")
	case strings.TrimSpace(f.trackerBackupHostPath) != "" && !filepath.IsAbs(strings.TrimSpace(f.trackerBackupHostPath)):
		return fmt.Errorf("--tracker-backup-host-path %q must be an absolute path", f.trackerBackupHostPath)
	case f.rehearsal && f.tracker:
		return errors.New("--tracker is for a live render: a rehearsal never runs trackerd, so drop --rehearsal or --tracker")
	case f.tracker && strings.TrimSpace(f.trackerDSNSecret) == "":
		return errors.New("--tracker needs --tracker-dsn-secret: name the Secret whose dsn key holds the tracker's connection string, or trackerd starts with no DSN")
	case f.tracker && strings.TrimSpace(f.proxyImage) == "":
		return errors.New("--tracker needs --proxy-image: the socat relay that publishes trackerd runs that image, and an empty one has nothing to run")
	case !f.tracker && strings.TrimSpace(f.trackerDSNSecret) != "":
		return errors.New("--tracker-dsn-secret is for the tracker: name --tracker with it, or drop the flag")
	case f.trackerBackup && !f.tracker:
		return errors.New("--tracker-backup needs --tracker: the dump reads the DSN trackerd reads, so name --tracker with it, or drop the flag")
	case f.trackerBackup && strings.TrimSpace(f.trackerBackupImage) == "":
		return errors.New("--tracker-backup needs --tracker-backup-image: name the postgres image the dump runs in, or the CronJob has no image to run")
	case f.noDaemonTrackerURL && !f.tracker:
		return errors.New("--no-daemon-tracker-url needs --tracker: it keeps TRACKER_URL off the daemon while trackerd runs, so name --tracker with it, or drop the flag")
	case !f.trackerBackup && strings.TrimSpace(f.trackerBackupImage) != "":
		return errors.New("--tracker-backup-image is for the nightly dump: name --tracker-backup with it, or drop the flag")
	case !filepath.IsAbs(f.configDir):
		return fmt.Errorf("--config-dir %q must be an absolute path: the create commands are run from another directory", f.configDir)
	case !filepath.IsAbs(f.openShellConfigDir):
		return fmt.Errorf("--openshell-config-dir %q must be an absolute path: the create commands are run from another directory", f.openShellConfigDir)
	}
	return nil
}

// withRecorded is f with every flag the operator did not name taken from r, the
// flags a live render recorded: the record is a default, and the command line
// wins over it. A flag the operator named keeps the value given, so `--cpu ""` is
// refused as empty rather than filled in from the file.
//
// named is the only source that says which flags the command line gave, so it is
// required: a caller that cannot answer would have every flag replaced by the
// record, silently discarding what the operator gave, and that is refused rather
// than read as "nothing was named".
func (f clusterRenderFlags) withRecorded(r clusterRenderFlags, named func(flag string) bool) (clusterRenderFlags, error) {
	if named == nil {
		return f, errors.New("--use-recorded cannot tell which flags the command line named, so the record cannot be replayed as defaults without replacing every flag given")
	}
	texts := []struct {
		flag string
		dst  *string
		src  string
	}{
		{"dir", &f.dir, r.dir},
		{"out", &f.out, r.out},
		{"namespace", &f.namespace, r.namespace},
		{"cpu", &f.cpu, r.cpu},
		{"cpu-request", &f.cpuRequest, r.cpuRequest},
		{"memory", &f.memory, r.memory},
		{"host-gateway", &f.hostGateway, r.hostGateway},
		{"proxy-image", &f.proxyImage, r.proxyImage},
		{"gateway-proxy-cpu", &f.gatewayProxyCPU, r.gatewayProxyCPU},
		{"registry-proxy-cpu", &f.registryProxyCPU, r.registryProxyCPU},
		{"polecat-image", &f.polecatImage, r.polecatImage},
		{"people-eater-image", &f.peopleEaterImage, r.peopleEaterImage},
		{"config-dir", &f.configDir, r.configDir},
		{"openshell-config-dir", &f.openShellConfigDir, r.openShellConfigDir},
		{"forge-host", &f.forgeHost, r.forgeHost},
		{"dolt-backup-host-path", &f.doltBackupHostPath, r.doltBackupHostPath},
		{"town-state-backup-host-path", &f.townStateBackupHostPath, r.townStateBackupHostPath},
		{"cloud-reports-host-path", &f.cloudReportsHostPath, r.cloudReportsHostPath},
		{"cloud-releases-host-path", &f.cloudReleasesHostPath, r.cloudReleasesHostPath},
		{"bd-gateway-url", &f.bdGatewayURL, r.bdGatewayURL},
		{"bd-gateway-token-secret", &f.bdGatewayTokenSecret, r.bdGatewayTokenSecret},
		{"bd-gateway-dolt-credential-secret", &f.bdGatewayDoltCredentialSecret, r.bdGatewayDoltCredentialSecret},
		{"bd-gateway-dolt-sql-credential-secret", &f.bdGatewayDoltSQLCredentialSecret, r.bdGatewayDoltSQLCredentialSecret},
		{"bd-gateway-reserved-actors-secret", &f.bdGatewayReservedActorsSecret, r.bdGatewayReservedActorsSecret},
		{"bd-gateway-tracker-token-secret", &f.bdGatewayTrackerTokenSecret, r.bdGatewayTrackerTokenSecret},
		{"daemon-tracker-token-secret", &f.daemonTrackerTokenSecret, r.daemonTrackerTokenSecret},
		{"tracker-dsn-secret", &f.trackerDSNSecret, r.trackerDSNSecret},
		{"tracker-backup-image", &f.trackerBackupImage, r.trackerBackupImage},
		{"tracker-backup-host-path", &f.trackerBackupHostPath, r.trackerBackupHostPath},
		{"daemon-bd-gateway-url", &f.daemonBdGatewayURL, r.daemonBdGatewayURL},
		{"bd-gateway-cpu-request", &f.bdGatewayCPURequest, r.bdGatewayCPURequest},
		{"bd-gateway-memory-request", &f.bdGatewayMemoryRequest, r.bdGatewayMemoryRequest},
		{"bd-gateway-memory-limit", &f.bdGatewayMemoryLimit, r.bdGatewayMemoryLimit},
		{"bd-gateway-gomemlimit", &f.bdGatewayGoMemLimit, r.bdGatewayGoMemLimit},
		{"bd-gateway-child-memory-limit", &f.bdGatewayChildMemoryLimit, r.bdGatewayChildMemoryLimit},
		{"dashboard-cpu-request", &f.dashboardCPURequest, r.dashboardCPURequest},
		{"dashboard-memory-request", &f.dashboardMemoryRequest, r.dashboardMemoryRequest},
		{"cluster", &f.cluster, r.cluster},
		{"sbx-manifests", &f.sbxManifests, r.sbxManifests},
		{"sbx-chart", &f.sbxChart, r.sbxChart},
		{"sbx-values", &f.sbxValues, r.sbxValues},
	}
	for _, p := range texts {
		if !named(p.flag) {
			*p.dst = p.src
		}
	}
	if !named("bd-gateway-max-concurrent") {
		f.bdGatewayMaxConcurrent = r.bdGatewayMaxConcurrent
	}
	if !named("bd-gateway-heap-profile-bytes") {
		f.bdGatewayHeapProfileBytes = r.bdGatewayHeapProfileBytes
	}
	if !named("bd-gateway-replicas") {
		f.bdGatewayReplicas = r.bdGatewayReplicas
	}
	// --mounted-secrets is a list, so it cannot sit in texts: an unnamed flag
	// takes the recorded list and its given bit together, so a record of an
	// explicit empty list replays as given and a record of an unnamed flag
	// replays as unset.
	if !named("mounted-secrets") {
		f.mountedSecrets = slices.Clone(r.mountedSecrets)
		f.mountedSecretsGiven = r.mountedSecretsGiven
	}
	switches := []struct {
		flag string
		dst  *bool
		src  bool
	}{
		{"rehearsal", &f.rehearsal, r.rehearsal},
		{"confirm-container-stopped", &f.confirmStopped, r.confirmStopped},
		{"with-helper", &f.withHelper, r.withHelper},
		{"dashboard", &f.dashboard, r.dashboard},
		{"bd-gateway-service-policy-applied", &f.bdGatewayServicePolicyApplied, r.bdGatewayServicePolicyApplied},
		{"bd-gateway-require-dolt-sql-credential", &f.bdGatewayRequireDoltSQLCredential, r.bdGatewayRequireDoltSQLCredential},
		{"tracker", &f.tracker, r.tracker},
		{"no-daemon-tracker-url", &f.noDaemonTrackerURL, r.noDaemonTrackerURL},
		{"tracker-backup", &f.trackerBackup, r.trackerBackup},
		{"include-static", &f.includeStatic, r.includeStatic},
	}
	for _, p := range switches {
		if !named(p.flag) {
			*p.dst = p.src
		}
	}
	// The flag's "was named" bit has no field in the record file: a live render
	// refuses an empty URL, so a recorded URL is one the operator gave, and the
	// loader answers the bit true for it. Carrying the bit over with the URL keeps
	// that answer beside the value it describes.
	if !named("daemon-bd-gateway-url") {
		f.daemonBdGatewayURLSet = r.daemonBdGatewayURLSet
	}
	return f, nil
}

// checkOutDir refuses an --out that holds anything, so the render never mixes
// its files with another apply set. A missing directory is fine: it is made.
func checkOutDir(path string) error {
	entries, err := os.ReadDir(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("--out %s cannot be read as a directory: %w", path, err)
	case len(entries) > 0:
		return fmt.Errorf("--out %s is not empty: the render writes into an empty or absent directory, so it refuses to mix its files with another apply set", path)
	}
	return nil
}

// validateCluster refuses an unknown --cluster, a gt-sbx run without one of its
// inputs and a control run given a gt-sbx input, before the town is looked up.
// An empty cluster reads as control.
func validateCluster(f clusterRenderFlags) error {
	sbxFlags := []struct{ flag, value string }{{"--sbx-manifests", f.sbxManifests}, {"--sbx-chart", f.sbxChart}, {"--sbx-values", f.sbxValues}}
	switch f.cluster {
	case "", clusterControl:
		var given []string
		for _, in := range sbxFlags {
			if in.value != "" {
				given = append(given, in.flag)
			}
		}
		if len(given) > 0 {
			return fmt.Errorf("%s is for --cluster %s only, and this run is the control cluster: drop it, or name --cluster %s; no file was written", strings.Join(given, ", "), clusterSbx, clusterSbx)
		}
		return nil
	case clusterSbx:
		if f.peopleEaterImage != "" {
			return fmt.Errorf("--people-eater-image is for the control cluster only, and this run is --cluster %s: drop it, or name no --cluster; no file was written", clusterSbx)
		}
		var missing []string
		if f.out == "" {
			missing = append(missing, "--out")
		}
		for _, in := range sbxFlags {
			if in.value == "" {
				missing = append(missing, in.flag)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("--cluster %s needs %s: the gt-sbx render reads and writes no file without them; no file was written", clusterSbx, strings.Join(missing, ", "))
		}
		return nil
	default:
		return fmt.Errorf("--cluster %q is not a cluster the render knows: want %s, the default, or %s; no file was written", f.cluster, clusterControl, clusterSbx)
	}
}

// resolveRenderDir is the one place the empty --dir default is resolved: dir when
// it is not blank, else the town's gastown checkout; a blank dir with no town
// returns findTown's error unchanged. The render and the values both call it.
func resolveRenderDir(dir string, findTown func() (string, error)) (string, error) {
	if strings.TrimSpace(dir) != "" {
		return dir, nil
	}
	root, err := findTown()
	if err != nil {
		return "", err
	}
	return renderDirUnder("", root), nil
}

// renderDirUnder is resolveRenderDir for a caller that has already found the
// town root, so it cannot fail: dir when it is not blank, else root's gastown
// checkout. The default is written only here.
func renderDirUnder(dir, root string) string {
	if strings.TrimSpace(dir) != "" {
		return dir
	}
	return filepath.Join(root, "gastown")
}

// runClusterRender writes the manifests for f into f.out and prints the
// Secret-creating commands. Every refusal happens before the first write.
func runClusterRender(d clusterRenderDeps, f clusterRenderFlags) error {
	if err := validateCluster(f); err != nil {
		return err
	}
	// The record describes the live pair that is running, so a rehearsal refuses to
	// write one: its flags would be replayed into a live render as a rehearsal. The
	// flags answer this alone, so it is refused before the town is looked up.
	if d.record.record && f.rehearsal {
		return errors.New("--record-flags is for a live render: the recorded flags describe the pair that is running, so drop --rehearsal, or drop --record-flags")
	}
	// The gt-sbx render takes its own three paths and the helm binary, and reads no
	// town and no control-cluster flag, so it is dispatched before any of the
	// control-only defaults and checks below.
	if f.cluster == clusterSbx {
		if err := runSbxRender(d, sbxRenderInputs{OutDir: f.out, Manifests: f.sbxManifests, Chart: f.sbxChart, Values: f.sbxValues, Helm: f.helm}); err != nil {
			return err
		}
		if !d.record.record {
			return nil
		}
		// The record is written at the gt-sbx file after the render, so it never
		// overwrites the control record and a run that writes none leaves the old one.
		root, err := d.findTown()
		if err != nil {
			return fmt.Errorf("cannot record the flags of the %s render: the town the record lives under cannot be found: %w; no record was written", clusterSbx, err)
		}
		pathFor := d.recordPathFor
		if pathFor == nil {
			pathFor = renderFlagsPathFor
		}
		path, err := pathFor(root, clusterSbx)
		if err != nil {
			return fmt.Errorf("cannot record the flags of the %s render: %w; no record was written", clusterSbx, err)
		}
		if err := d.saveRecord(path, f); err != nil {
			return fmt.Errorf("cannot write the recorded render flags %s, and the %s render wrote its files: %w; no record was written", path, clusterSbx, err)
		}
		return nil
	}
	// A run with either record flag needs the town before its flags resolve: the
	// record is under the town root, and --use-recorded fills --dir, --out and the
	// rest from it. An ordinary run reaches the town once its flags are checked: a
	// run that names no --dir resolves that default from the town before the image
	// pair is read, and a run that names one reads the pair first, so a wrong flag
	// is refused before either is read.
	var memoRoot string
	var haveTown bool
	findTown := func() (string, error) {
		if haveTown {
			return memoRoot, nil
		}
		root, err := d.findTown()
		if err != nil {
			return "", fmt.Errorf("not in a Gas Town workspace, so the pod's environment cannot be read: %w", err)
		}
		memoRoot, haveTown = root, true
		return root, nil
	}
	var recordPath string
	if d.record.record || d.record.use {
		root, err := findTown()
		if err != nil {
			return err
		}
		recordPath = renderFlagsPathIn(root)
	}
	if d.record.use {
		// The recorded flags are this run's defaults, and the replay takes them
		// before anything reads the flags: they are the last live render's --dir,
		// --out, --cpu and the rest, so a replay names only what it changes.
		rec, ok, err := loadRenderFlags(recordPath)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("--use-recorded: no render has recorded its flags at %s, so there are no defaults to take; run a live render with --record-flags first, or drop the flag, and no file was written", recordPath)
		}
		f, err = f.withRecorded(rec, d.record.named)
		if err != nil {
			return err
		}
	}
	if f.configDir == "" {
		dir, err := xdgConfigSubdir("gt", d.getenv, d.userHome)
		if err != nil {
			return err
		}
		f.configDir = dir
	}
	if f.openShellConfigDir == "" {
		dir, err := xdgConfigSubdir("openshell", d.getenv, d.userHome)
		if err != nil {
			return err
		}
		f.openShellConfigDir = dir
	}
	if err := f.validate(); err != nil {
		return err
	}
	if err := checkOutDir(f.out); err != nil {
		return err
	}
	// A run that names no --dir reads the town's own checkout: <town>/gastown is
	// the directory imagevalues.PathIn names under the town, where the render also
	// writes the running values file. The lookup runs only here, after the flags
	// are checked, so a bad flag is the refusal heard before the town is read.
	dir, err := resolveRenderDir(f.dir, findTown)
	if err != nil {
		return err
	}
	f.dir = dir
	v, pair, townRoot, err := clusterRenderValues(d, f, findTown)
	if err != nil {
		return err
	}
	namespace := f.namespace
	if namespace == "" {
		namespace = k8sdaemon.DefaultNamespace
	}
	m, err := d.build(v)
	if err != nil {
		return fmt.Errorf("cannot render the manifests, and no file was written: %w", err)
	}
	var stream bytes.Buffer
	if err := d.render(&stream, m); err != nil {
		return fmt.Errorf("cannot encode the manifests, and no file was written: %w", err)
	}
	ownSecretKeys := make([]applyKey, len(m.Secrets))
	for i, s := range m.Secrets {
		ownSecretKeys[i] = applyKey{kind: secretKind, name: s.Metadata.Name, namespace: s.Metadata.Namespace}
	}
	objects, err := applyObjects(stream.Bytes(), yaml.Marshal, m.Static, ownSecretKeys)
	if err != nil {
		return err
	}
	if f.withHelper {
		helper, err := d.buildHelper(v)
		if err != nil {
			return fmt.Errorf("cannot render the seed helper, and no file was written: %w", err)
		}
		var body bytes.Buffer
		if err := d.encode(&body, helper); err != nil {
			return fmt.Errorf("cannot encode the seed helper, and no file was written: %w", err)
		}
		objects = append(objects, applyObject{rank: applyRank["Pod"], kind: "Pod", name: k8sdaemon.HelperName, body: body.Bytes()})
	}
	if f.peopleEaterImage != "" {
		_, docs, err := peopleEaterDocuments(f)
		if err != nil {
			return fmt.Errorf("cannot render the people-eater service, and no file was written: %w", err)
		}
		for _, obj := range docs {
			var body bytes.Buffer
			if err := d.encode(&body, obj.Value); err != nil {
				return fmt.Errorf("cannot encode the people-eater service, and no file was written: %w", err)
			}
			objects = append(objects, applyObject{rank: applyRank[obj.Kind], kind: obj.Kind, name: obj.Name, body: body.Bytes()})
		}
	}
	// The reader ranks past the CronJob, so it is the last file written. It is
	// not applied with the rest: trackerBackupReaderLine says so. A host
	// directory replaces the claim, so there is no claim for a reader to mount.
	if f.trackerBackup && f.trackerBackupHostPath == "" {
		reader, err := d.buildTrackerBackupReader(v)
		if err != nil {
			return fmt.Errorf("cannot render the tracker dump's reader, and no file was written: %w", err)
		}
		var body bytes.Buffer
		if err := d.encode(&body, reader); err != nil {
			return fmt.Errorf("cannot encode the tracker dump's reader, and no file was written: %w", err)
		}
		objects = append(objects, applyObject{rank: applyRank["CronJob"] + 1, kind: "Pod", name: k8sdaemon.TrackerBackupReaderName, body: body.Bytes()})
	}
	sort.SliceStable(objects, func(i, j int) bool { return objects[i].rank < objects[j].rank })
	lines, err := secretCreateLines(m, namespace, f.configDir, f.openShellConfigDir, townRoot)
	if err != nil {
		return err
	}
	if err := d.mkdirAll(f.out); err != nil {
		return fmt.Errorf("cannot create --out %s: %w", f.out, err)
	}
	for i := range objects {
		objects[i].file = fmt.Sprintf("%02d-%s-%s.yaml", i+1, strings.ToLower(objects[i].kind), objects[i].name)
		path := filepath.Join(f.out, objects[i].file)
		if err := d.writeFile(path, objects[i].body); err != nil {
			return fmt.Errorf("cannot write %s: %w", path, err)
		}
	}
	// The pair-ready check reads the running commit from the town's own values
	// file, and nothing else writes it. A live render writes it after the
	// manifests, so a failed manifest write leaves the running commit as it was.
	townValues := imagevalues.PathIn(filepath.Join(townRoot, "gastown"))
	if !f.rehearsal {
		if err := d.writeTownValues(townValues, pair); err != nil {
			return fmt.Errorf("cannot write the running values file %s, and the manifests are written: %w", townValues, err)
		}
	}
	// The record names the flags this run used, so a replay renders the same pod,
	// apart from --dir and --out: both are places on the machine that ran the
	// render, not properties of the pods. They are saved empty because an empty
	// dir resolves to the town's own gastown checkout on replay (resolveRenderDir)
	// and every replay names its own --out. With no recorded dir, drift and roll
	// read that checkout too (clusterRenderValues), where the last live render
	// wrote its pair. It is written after the manifests, so a render that wrote
	// none leaves the previous render's flags in place.
	if d.record.record {
		rec := f
		rec.dir, rec.out = "", ""
		if err := d.saveRecord(recordPath, rec); err != nil {
			return fmt.Errorf("cannot write the recorded render flags, and the manifests are written: %w", err)
		}
	}
	fmt.Fprintf(d.out, "Wrote %d manifests to %s, in apply order:\n", len(objects), f.out)
	for _, o := range objects {
		fmt.Fprintf(d.out, "  %s\n", o.file)
	}
	fmt.Fprintf(d.out, "Values: commit %s, daemon image %s\n", pair.Commit, pair.Daemon)
	fmt.Fprintln(d.out, "Apply the namespace file first so it exists. Then create each Secret from its file, and apply the rest in the order listed:")
	for _, l := range lines {
		fmt.Fprintf(d.out, "  %s\n", l)
	}
	// The DSN Secret is read by trackerd as an environment variable, so no volume
	// names it and no create line above covers it. The render names it and never
	// reads its value.
	if f.tracker {
		fmt.Fprintf(d.out, "  %s\n", trackerSecretLine(strings.TrimSpace(f.trackerDSNSecret)))
	}
	if f.trackerBackup {
		fmt.Fprintf(d.out, "  %s\n", trackerBackupLine(strings.TrimSpace(f.trackerBackupImage), strings.TrimSpace(f.trackerDSNSecret)))
		if f.trackerBackupHostPath == "" {
			fmt.Fprintf(d.out, "  %s\n", trackerBackupReaderLine())
		}
	}
	// The daemon's gateway Secret is operator-created and skipped by secretCreateLines,
	// so this note names it in its place. The render never reads the token. The
	// in-cluster default sets the URL without the flag, so the note reads the Values.
	if v.DaemonBdGatewayURL != "" {
		fmt.Fprintf(d.out, "  %s\n", daemonBdGatewayTokenLine())
	}
	// The gateway's own tokens are the same kind of Secret: named here, never created.
	if v.BdGatewayImage != "" {
		fmt.Fprintf(d.out, "  %s\n", bdGatewayTokensLine(v.BdGatewayTokenSecret))
	}
	if !f.rehearsal {
		fmt.Fprintf(d.out, "Wrote the running values file to %s. The daemon pod reads its own town copy, so copy it there too:\n", townValues)
		fmt.Fprintf(d.out, "  %s\n", podValuesCopyLine(namespace, townValues))
	}
	if d.record.record {
		fmt.Fprintf(d.out, "Recorded the flags this render used to %s; --use-recorded takes them as a later run's defaults\n", recordPath)
	}
	if d.record.use {
		fmt.Fprintf(d.out, "Took the flags recorded at %s as defaults; a flag given on this command line took precedence\n", recordPath)
	}
	return nil
}

// clusterRenderValues builds the daemon's Values from f and the reads d makes of
// the host, and returns them with the image pair it loaded and the town root it
// read them against. It is the one place the command's flags become Values, and
// it resolves a blank --dir from the town first, so a caller holding a record
// with no dir (drift, roll) reads the same checkout the render defaults to. An
// empty --bd-gateway-token-secret takes its default here too, so a record with
// none renders the gateway the way the render does.
// findTown is the run's memoized lookup: a run that named --dir never calls it
// for the default, and a blank one with no town refuses with findTown's error.
// A wrong flag or a missing pair is the refusal heard before the town's
// daemon.env or secrets manifest. The caller takes the root from the return, so
// the render never looks the town up a second time.
func clusterRenderValues(d clusterRenderDeps, f clusterRenderFlags, findTown func() (string, error)) (k8sdaemon.Values, imagevalues.Values, string, error) {
	// An empty token Secret takes the default here, on this copy of the flags: the
	// record names the Secret the live Deployment names or nothing, so a drift,
	// roll or replay must render the gateway the way the render does.
	if f.bdGatewayTokenSecret == "" {
		f.bdGatewayTokenSecret = defaultBdGatewayTokenSecret
	}
	dir, err := resolveRenderDir(f.dir, findTown)
	if err != nil {
		return k8sdaemon.Values{}, imagevalues.Values{}, "", err
	}
	f.dir = dir
	pair, ok, err := imagevalues.LoadIn(f.dir)
	if err != nil {
		return k8sdaemon.Values{}, imagevalues.Values{}, "", fmt.Errorf("reading the image values under %s: %w", f.dir, err)
	}
	if !ok {
		return k8sdaemon.Values{}, imagevalues.Values{}, "", fmt.Errorf("--dir %s holds no image pair at %s, and a render needs the daemon's digest: run gt update images first", f.dir, imagevalues.PathIn(f.dir))
	}
	// A values file with no bd image renders no gateway to mount the credential.
	if f.bdGatewayDoltCredentialSecret != "" && pair.Bd == "" {
		return k8sdaemon.Values{}, imagevalues.Values{}, "", errors.New("--bd-gateway-dolt-credential-secret needs a bd image in the values file under --dir: no gateway renders to mount the credential, so run gt update images --bd, or drop the flag")
	}
	// A values file with no bd image renders no gateway to mount the reserved actors.
	if f.bdGatewayReservedActorsSecret != "" && pair.Bd == "" {
		return k8sdaemon.Values{}, imagevalues.Values{}, "", errors.New("--bd-gateway-reserved-actors-secret needs a bd image in the values file under --dir: no gateway renders to mount the list, so run gt update images --bd, or drop the flag")
	}
	// A values file with no bd image renders no gateway to run the sql verb as the credential.
	if f.bdGatewayDoltSQLCredentialSecret != "" && pair.Bd == "" {
		return k8sdaemon.Values{}, imagevalues.Values{}, "", errors.New("--bd-gateway-dolt-sql-credential-secret needs a bd image in the values file under --dir: no gateway renders to run the sql verb as the credential, so run gt update images --bd, or drop the flag")
	}
	// A values file with no bd image renders no gateway to carry the tracker token.
	if f.bdGatewayTrackerTokenSecret != "" && pair.Bd == "" {
		return k8sdaemon.Values{}, imagevalues.Values{}, "", errors.New("--bd-gateway-tracker-token-secret needs a bd image in the values file under --dir: no gateway renders to carry the tracker token, so run gt update images --bd, or drop the flag")
	}
	townRoot, err := findTown()
	if err != nil {
		return k8sdaemon.Values{}, imagevalues.Values{}, "", err
	}
	env, err := d.containerEnv(townRoot)
	if err != nil {
		return k8sdaemon.Values{}, imagevalues.Values{}, "", fmt.Errorf("reading the town's daemon.env for the pod's environment: %w", err)
	}
	manifestPath := filepath.Join(f.dir, secretsManifestRelPath)
	data, err := d.readFile(manifestPath)
	// A render may run in a checkout with no secrets.yaml, so with
	// embeddedSecretsManifestOnMissing a manifest that does not exist reads the
	// copy deploy/daemon embeds. Only fs.ErrNotExist falls back: a manifest that
	// is present but unreadable refuses for every caller.
	if d.embeddedSecretsManifestOnMissing && errors.Is(err, fs.ErrNotExist) {
		data, err = daemonfiles.SecretsManifest, nil
	}
	if err != nil {
		return k8sdaemon.Values{}, imagevalues.Values{}, "", fmt.Errorf("reading the secrets manifest %s: %w", manifestPath, err)
	}
	secrets, err := manifestdata.ParseSecretsManifest(data)
	if err != nil {
		return k8sdaemon.Values{}, imagevalues.Values{}, "", fmt.Errorf("the secrets manifest %s is refused: %w", manifestPath, err)
	}
	// The dashboard's token is the viewer entry's Secret. The manifest marks that
	// entry optional, and a pod that mounts a Secret that does not exist stays in
	// ContainerCreating, so the values are refused before anything is written.
	if f.dashboard && !slices.ContainsFunc(secrets.Files, func(s manifestdata.SecretFile) bool {
		return s.Name == k8sdaemon.ViewerTokenFile
	}) {
		return k8sdaemon.Values{}, imagevalues.Values{}, "", fmt.Errorf("--dashboard needs the %s entry in %s: the dashboard reads its Forgejo token from that Secret, and a pod that mounts a missing Secret stays in ContainerCreating; no file was written", k8sdaemon.ViewerTokenFile, manifestPath)
	}
	hmConfigPath := filepath.Join(townRoot, filepath.FromSlash(k8sdaemon.HMConfigSource))
	// probe is today's host read for one optional Secret, used only when no
	// --mounted-secrets was given. The cloud check key is probed in every render.
	// A rehearsal reads neither the hm config nor the DeepSeek or SMTP key file,
	// since it mounts none of them, so their answers stay false. The resolver asks
	// for the four names, so a name that is none of the other three is the hm config.
	probe := func(name string) (bool, error) {
		switch {
		case name == secretMountCloudCheck:
			return cloudCheckKeyConfigured(f.configDir, d.lstat)
		case f.rehearsal:
			return false, nil
		case name == secretMountDeepSeek:
			return deepSeekBalanceKeyConfigured(f.configDir, d.lstat, d.stat)
		case name == secretMountSMTPPassword:
			return smtpPasswordConfigured(f.configDir, d.lstat, d.stat)
		}
		return hmConfigConfigured(hmConfigPath, d.lstat)
	}
	hmConfig, deepSeekBalanceKey, cloudCheckKey, smtpPassword, err := resolveSecretMounts(f.mountedSecrets, f.mountedSecretsGiven, probe)
	if err != nil {
		return k8sdaemon.Values{}, imagevalues.Values{}, "", err
	}
	// A rehearsal mounts none of the four: it runs beside the live pod and
	// carries no live credential (withDefaults clears the cloud check, DeepSeek
	// and SMTP keys, and the values refuse the hm config). A given list that
	// names one is refused here rather than silently dropped, so a list never
	// claims a mount the rehearsal does not make.
	if f.rehearsal && f.mountedSecretsGiven && (hmConfig || deepSeekBalanceKey || cloudCheckKey || smtpPassword) {
		return k8sdaemon.Values{}, imagevalues.Values{}, "", fmt.Errorf("--mounted-secrets %q: a rehearsal mounts none of the four optional Secrets (%s, %s, %s, %s); drop the flag or render the live pod without --rehearsal", strings.Join(f.mountedSecrets, ","), secretMountHMConfig, secretMountDeepSeek, secretMountCloudCheck, secretMountSMTPPassword)
	}
	// A pod whose hm mounts no config reads its defaults, which name the pod's
	// own loopback, so it reaches neither the town's database nor the host's
	// embedder and reranker. The values are refused rather than a pod written
	// that cannot work. A given list names the mounts itself, so this
	// refusal is for an unset flag only.
	if !f.mountedSecretsGiven && !f.rehearsal && !hmConfig {
		return k8sdaemon.Values{}, imagevalues.Values{}, "", fmt.Errorf("the derived hm config is absent at %s: without it the pod's hm reads its defaults, which name the pod's own loopback; run gt daemon compose write first, and no file was written", hmConfigPath)
	}
	v := k8sdaemon.Values{
		Namespace:               f.namespace,
		Rehearsal:               f.rehearsal,
		IncludeStatic:           f.includeStatic,
		Secrets:                 secrets.Files,
		CloudCheckKey:           cloudCheckKey,
		DeepSeekBalanceKey:      deepSeekBalanceKey,
		SMTPPassword:            smtpPassword,
		HMConfig:                hmConfig,
		Image:                   pair.Daemon,
		ProxyImage:              f.proxyImage,
		GatewayProxyCPU:         strings.TrimSpace(f.gatewayProxyCPU),
		RegistryProxyCPU:        strings.TrimSpace(f.registryProxyCPU),
		PolecatImage:            f.polecatImage,
		Env:                     env,
		CPU:                     f.cpu,
		CPURequest:              strings.TrimSpace(f.cpuRequest),
		Memory:                  f.memory,
		ConfirmContainerStopped: f.confirmStopped,
		HostGatewayIP:           f.hostGateway,
		Dashboard:               f.dashboard,
		BdGatewayURL:            strings.TrimSpace(f.bdGatewayURL),
		Tracker:                 f.tracker,
		NoTrackerURL:            f.noDaemonTrackerURL,
		TrackerDSNSecret:        strings.TrimSpace(f.trackerDSNSecret),
		TrackerBackup:           f.trackerBackup,
		TrackerBackupImage:      strings.TrimSpace(f.trackerBackupImage),
		TrackerBackupHostPath:   strings.TrimSpace(f.trackerBackupHostPath),
		DaemonBdGatewayURL:      strings.TrimSpace(f.daemonBdGatewayURL),
		BdGatewayCPURequest:     strings.TrimSpace(f.bdGatewayCPURequest),
		BdGatewayMemoryRequest:  strings.TrimSpace(f.bdGatewayMemoryRequest),
		BdGatewayMemoryLimit:    strings.TrimSpace(f.bdGatewayMemoryLimit),
		BdGatewayGoMemLimit:     strings.TrimSpace(f.bdGatewayGoMemLimit),
		DashboardCPURequest:     strings.TrimSpace(f.dashboardCPURequest),
		DashboardMemoryRequest:  strings.TrimSpace(f.dashboardMemoryRequest),
	}
	v.BdGatewayChildMemoryLimit = strings.TrimSpace(f.bdGatewayChildMemoryLimit)
	if f.peopleEaterImage != "" {
		v.PeopleEaterSecret = peopleEaterSecretName
	}
	if !f.rehearsal {
		// The live pod's arguments equal the live compose command's: the om token
		// file and the forge host with the landing bot's token.
		v.OMToken = true
		v.ForgeHost = strings.TrimSpace(f.forgeHost)
		v.DoltBackupHostPath = f.doltBackupHostPath
	}
	// The daemon mounts the town-state directory read-write live and read-only in
	// a rehearsal, so a named flag reaches Values in either render.
	v.TownStateBackupHostPath = f.townStateBackupHostPath
	// The daemon mounts both cloud directories read-only in a rehearsal too, so a
	// named flag reaches Values in either render.
	v.CloudReportsHostPath = f.cloudReportsHostPath
	v.CloudReleasesHostPath = f.cloudReleasesHostPath
	// The daemon's tracker token rides on TRACKER_URL, which renders only with
	// --tracker; the flag's refusals keep it off a rehearsal and off --no-daemon-tracker-url.
	v.DaemonTrackerTokenSecret = strings.TrimSpace(f.daemonTrackerTokenSecret)
	// A values file that names a bd image renders the gateway, and points its clients
	// at the gateway's Service and its push Service. A flag that names a URL wins. A
	// rehearsal renders no gateway: it mounts no token and builds no hostAliases
	// entry, which the gateway needs, so no default URL is set there.
	if pair.Bd != "" && !f.rehearsal {
		namespace := f.namespace
		if namespace == "" {
			namespace = k8sdaemon.DefaultNamespace
		}
		inCluster := inClusterBdGatewayURL(namespace)
		v.BdGatewayImage = pair.Bd
		v.BdGatewayTokenSecret = strings.TrimSpace(f.bdGatewayTokenSecret)
		v.BdGatewayDoltCredentialSecret = strings.TrimSpace(f.bdGatewayDoltCredentialSecret)
		v.BdGatewayDoltSQLCredentialSecret = strings.TrimSpace(f.bdGatewayDoltSQLCredentialSecret)
		v.BdGatewayRequireDoltSQLCredential = f.bdGatewayRequireDoltSQLCredential
		v.BdGatewayReservedActorsSecret = strings.TrimSpace(f.bdGatewayReservedActorsSecret)
		v.BdGatewayTrackerTokenSecret = strings.TrimSpace(f.bdGatewayTrackerTokenSecret)
		v.BdGatewayMaxConcurrent = f.bdGatewayMaxConcurrent
		v.BdGatewayHeapProfileBytes = f.bdGatewayHeapProfileBytes
		v.BdGatewayReplicas = f.bdGatewayReplicas
		// The render cannot see the cluster, so the push URLs below are refused
		// unless the operator says the Service policy that bounds the name is
		// applied.
		v.BdGatewayServicePolicyApplied = f.bdGatewayServicePolicyApplied
		if v.DaemonBdGatewayURL == "" {
			v.DaemonBdGatewayURL = inCluster
		}
		if f.dashboard && v.BdGatewayURL == "" {
			v.BdGatewayURL = inCluster
		}
		// The push Service is its own address: it publishes an unready gateway, so
		// the pusher reaches the push listener while the readiness probe is still
		// false.
		push := inClusterBdGatewayPushURL(namespace)
		if v.DaemonBdGatewayPushURL == "" {
			v.DaemonBdGatewayPushURL = push
		}
		if f.dashboard && v.BdGatewayPushURL == "" {
			v.BdGatewayPushURL = push
		}
	}
	return v, pair, townRoot, nil
}

// podValuesCopyLine is the one command that copies the town's values file into
// the daemon pod's town copy. The daemon container runs with the town root at
// TownRootPath, so the pod reads the file at TownRootPath/gastown. The copy
// goes to a .tmp file first; test -s refuses an empty copy, which is what a
// missing -i leaves, and mv replaces the pod's file only after that check. The
// line is printed for the operator and never run.
func podValuesCopyLine(namespace, src string) string {
	dst := k8sdaemon.TownRootPath + "/gastown/" + imagevalues.DefaultRelPath
	dir := k8sdaemon.TownRootPath + "/gastown/" + filepath.Dir(imagevalues.DefaultRelPath)
	tmp := dst + ".tmp"
	inner := fmt.Sprintf("mkdir -p %s && cat > %s && test -s %s && mv %s %s",
		shellQuote(dir), shellQuote(tmp), shellQuote(tmp), shellQuote(tmp), shellQuote(dst))
	return fmt.Sprintf("kubectl -n %s exec -i deploy/%s -c %s -- sh -c %s < %s",
		shellQuote(namespace), k8sdaemon.Name, k8sdaemon.Name, shellQuote(inner), shellQuote(src))
}

// applyRank orders the kinds a render writes. A seed helper Pod fills the
// claims before the daemon starts, so it applies ahead of the Deployment.
var applyRank = map[string]int{
	"Namespace":             1,
	"PersistentVolumeClaim": 2,
	"ServiceAccount":        3,
	"Service":               4,
	"NetworkPolicy":         4,
	"Role":                  5,
	"RoleBinding":           5,
	"ClusterRoleBinding":    5,
	"Pod":                   6,
	"Deployment":            7,
	"CronJob":               8,
}

// applyObject is one document of the apply set: its kind and name, its rank in
// the apply order, the numbered file it is written to, and its bytes.
type applyObject struct {
	rank int
	kind string
	name string
	file string
	body []byte
}

// cloudCheckKeyConfigured reports whether the operator's config directory holds
// the key file the gt-cloud-check-gcp Secret is created from. The patrol runs
// without the key (one log line), and the pod must not mount a Secret that was
// never created, so the mount and its create line are rendered only for a
// configured key. A path that cannot be read for any other reason refuses the
// render rather than guessing the file away.
func cloudCheckKeyConfigured(configDir string, lstat func(string) (fs.FileInfo, error)) (bool, error) {
	path := filepath.Join(configDir, k8sdaemon.CloudCheckKeyFile)
	switch _, err := lstat(path); {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("the cloud check's key file %s cannot be read, so the render cannot tell whether to mount it: %w", path, err)
	}
	return true, nil
}

// deepSeekBalanceKeyConfigured reports whether the operator's config directory
// holds the deepseek.env file the gt-deepseek-balance Secret is created from.
// The patrol runs without the key (one log line and no fetch), and the pod must
// not mount a Secret that was never created, so the mount and its create line
// are rendered only for a configured key: a regular file, or a symlink that
// resolves to one. A directory, a special file or a dangling symlink is not
// configured (the render goes on without the mount), since a create line over
// it could not read it. A path that cannot be inspected for any other reason
// refuses the render rather than guessing the file away.
func deepSeekBalanceKeyConfigured(configDir string, lstat, stat func(string) (fs.FileInfo, error)) (bool, error) {
	return configFileConfigured(configDir, k8sdaemon.DeepSeekBalanceFile, "the deepseek balance key file", lstat, stat)
}

// smtpPasswordConfigured reports whether the config directory holds the smtp.env
// file the gt-smtp Secret is created from, answering as deepSeekBalanceKeyConfigured
// does. The file's content is never read.
func smtpPasswordConfigured(configDir string, lstat, stat func(string) (fs.FileInfo, error)) (bool, error) {
	return configFileConfigured(configDir, k8sdaemon.SMTPSecretFile, "the SMTP password file", lstat, stat)
}

// configFileConfigured reports whether the named file in the config directory is
// a regular file or a symlink to one. The what argument names the file in an
// error.
func configFileConfigured(configDir, name, what string, lstat, stat func(string) (fs.FileInfo, error)) (bool, error) {
	path := filepath.Join(configDir, name)
	info, err := lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("%s %s cannot be inspected, so the render cannot tell whether to mount it: %w", what, path, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		info, err = stat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return false, nil
		case err != nil:
			return false, fmt.Errorf("%s %s is a symlink that cannot be followed, so the render cannot tell whether to mount it: %w", what, path, err)
		}
	}
	return info.Mode().IsRegular(), nil
}

// hmConfigConfigured reports whether the derived hm config exists under the town
// root, the file the Secret gt-hm-config is created from. The pod reads its
// database and its embedder and reranker from that file, so a live render mounts
// it and sets HM_CONFIG only when it is there, and refuses when it is absent: a
// pod without it reads its defaults, which name the pod's own loopback. A path
// that cannot be read for any other reason refuses the render too.
func hmConfigConfigured(path string, lstat func(string) (fs.FileInfo, error)) (bool, error) {
	switch _, err := lstat(path); {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("the derived hm config %s cannot be read, so the render cannot tell whether to mount it: %w", path, err)
	}
	return true, nil
}

// applyKey identifies one document of the stream: its kind, name and namespace.
// A cluster-scoped document names no namespace.
type applyKey struct{ kind, name, namespace string }

// staticApplyRank is the rank the static documents apply at. Build already
// ordered the set (cluster-scoped first) and Render writes it right after the
// ServiceAccount, so the set keeps that order and lands between the
// ServiceAccount and the Services whose admission policies it holds.
var staticApplyRank = applyRank["ServiceAccount"]

// applyObjects splits a rendered stream into its documents. The render's own
// Secrets are dropped: an applied placeholder would make the operator's
// `kubectl create secret` fail with AlreadyExists, so they are created from the
// operator's files. A static document is kept — the static Secret among them,
// which carries no data and the cluster fills in — as the bytes it was reviewed
// in, since an apply sends the document, not a placeholder. A stream Secret
// whose key is both the render's own and a static document's is refused: the
// static bytes applied in its place would make the operator's
// `kubectl create secret` fail the same way. ownSecrets names the render's own
// Secrets, so the caller passes m.Secrets' keys. marshal re-encodes each of the
// render's own documents' nodes; the render passes yaml.Marshal.
func applyObjects(stream []byte, marshal func(any) ([]byte, error), static []k8s.StaticObject, ownSecrets []applyKey) ([]applyObject, error) {
	// The static set is the authority on which document is static: a key here
	// is a reviewed document, so it is applied rather than read as a Secret to
	// create from a file.
	staticDocs := make(map[applyKey]k8s.StaticObject, len(static))
	for _, object := range static {
		staticDocs[applyKey{kind: object.Kind, name: object.Name, namespace: object.Namespace}] = object
	}
	own := make(map[applyKey]struct{}, len(ownSecrets))
	for _, ownKey := range ownSecrets {
		own[ownKey] = struct{}{}
	}
	var out []applyObject
	dec := yaml.NewDecoder(bytes.NewReader(stream))
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("reading the rendered manifests back: %w", err)
		}
		var head struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name      string `yaml:"name"`
				Namespace string `yaml:"namespace"`
			} `yaml:"metadata"`
		}
		if err := doc.Decode(&head); err != nil {
			return nil, fmt.Errorf("reading a rendered document's kind: %w", err)
		}
		key := applyKey{kind: head.Kind, name: head.Metadata.Name, namespace: head.Metadata.Namespace}
		staticObject, isStatic := staticDocs[key]
		if _, collision := own[key]; isStatic && collision {
			return nil, fmt.Errorf("the rendered manifests hold %s, which is also a Secret the render writes, so the static bytes would stand in for it", staticObjectLabel(staticObject))
		}
		if head.Kind == "Secret" && !isStatic {
			continue
		}
		rank, ok := applyRank[head.Kind]
		if isStatic {
			rank, ok = staticApplyRank, true
		}
		if !ok {
			return nil, fmt.Errorf("the rendered manifests hold a %s, which has no place in the apply order", head.Kind)
		}
		// The tracker-backup claim applies with the dump's CronJob, after
		// trackerd's Deployment, not in the claims' place ahead of the daemon.
		if head.Kind == "PersistentVolumeClaim" && head.Metadata.Name == k8sdaemon.TrackerBackupClaim {
			rank = applyRank["CronJob"]
		}
		var body []byte
		if isStatic {
			body = staticObject.Doc
		} else if body, err = marshal(&doc); err != nil {
			return nil, fmt.Errorf("encoding a rendered %s: %w", head.Kind, err)
		}
		out = append(out, applyObject{rank: rank, kind: head.Kind, name: head.Metadata.Name, body: body})
	}
}

// secretCreateLines prints one `kubectl create secret generic` line for each
// Secret the Deployment mounts, in the Deployment's volume order. A config
// entry's source is its file in configDir; the openshell tree's keys are each
// file under openShellDir, named by the volume's items. The hm config's source
// is the derived file under townRoot. A mounted Secret the render did not write
// is refused, since its line could not be printed.
func secretCreateLines(m k8sdaemon.Manifests, namespace, configDir, openShellDir, townRoot string) ([]string, error) {
	secrets := make(map[string]k8sdaemon.Secret, len(m.Secrets))
	for _, s := range m.Secrets {
		secrets[s.Metadata.Name] = s
	}
	var lines []string
	for _, vol := range m.Deployment.Spec.Template.Spec.Volumes {
		if vol.Secret == nil {
			continue
		}
		name := vol.Secret.SecretName
		// The daemon's gateway token Secret is operator-created and named by its own
		// note (daemonBdGatewayTokenLine), so it has no create line here.
		if name == k8sdaemon.BdGatewayDaemonSecretName {
			continue
		}
		// The daemon's tracker token Secret is operator-created too: the operator
		// creates it, and the render never writes it, so it has no create line here.
		// The volume name decides this, since the operator chooses the Secret's name.
		if vol.Name == liveDaemonTrackerTokenSecretVolume {
			continue
		}
		sec, ok := secrets[name]
		if !ok {
			return nil, fmt.Errorf("the Deployment mounts Secret %s, which the render did not write, so no create command can be printed for it", name)
		}
		source := sec.Metadata.Annotations[k8sdaemon.SourceFileAnnotation]
		if source == "" {
			return nil, fmt.Errorf("the Deployment mounts Secret %s, which has no source file annotation, so no create command can be printed for it", name)
		}
		var froms []string
		if source == manifestdata.OpenShellEntry.Name {
			if len(vol.Secret.Items) == 0 {
				return nil, fmt.Errorf("Secret %s is the openshell tree but its volume names no files", name)
			}
			for _, item := range vol.Secret.Items {
				froms = append(froms, fromFileArg(item.Key, filepath.Join(openShellDir, item.Path)))
			}
		} else if source == k8sdaemon.CloudCheckKeyFile {
			// The Secret's data key is the file name the pod mounts, not the
			// operator's config-directory file name it is created from.
			froms = append(froms, fromFileArg(k8sdaemon.CloudCheckKeyKey, filepath.Join(configDir, source)))
		} else if source == k8sdaemon.HMConfigSource {
			// The Secret's data key is the file name the pod mounts; the source is
			// the derived file the compose write leaves under the town root.
			froms = append(froms, fromFileArg(k8sdaemon.HMConfigKey, filepath.Join(townRoot, filepath.FromSlash(source))))
		} else {
			froms = append(froms, fromFileArg(source, filepath.Join(configDir, source)))
		}
		lines = append(lines, fmt.Sprintf("kubectl -n %s create secret generic %s %s", shellQuote(namespace), shellQuote(name), strings.Join(froms, " ")))
	}
	return lines, nil
}

// trackerSecretLine names the Secret trackerd reads its DSN from, and the key.
// It is a note, not a create command: the operator creates the Secret, and the
// render never sees the DSN.
func trackerSecretLine(name string) string {
	return fmt.Sprintf("trackerd reads its DSN from Secret %s under key %s: create it yourself before the apply; this render does not read it", name, k8sdaemon.TrackerDSNKey)
}

// trackerBackupLine names the image the nightly dump runs in and the Secret it
// reads its DSN from, the one trackerd reads. It is a note, like trackerSecretLine:
// the render never sees the DSN.
func trackerBackupLine(image, secret string) string {
	return fmt.Sprintf("the nightly tracker dump runs in image %s and reads its DSN from Secret %s under key %s, the same Secret trackerd reads; this render does not read it", image, secret, k8sdaemon.TrackerDSNKey)
}

// daemonBdGatewayTokenLine names the Secret the daemon reads the bd gateway's token
// from, and where the pod mounts it. It is a note, like trackerBackupLine: the
// operator creates the Secret, and the render neither creates it nor reads the
// token.
func daemonBdGatewayTokenLine() string {
	return fmt.Sprintf("the daemon reads its bd gateway token from Secret %s under key %s, mounted at %s: create it yourself before the apply; this render does not create it or read the token", k8sdaemon.BdGatewayDaemonSecretName, k8sdaemon.BdGatewayTokenKey, k8sdaemon.BdGatewayTokenDir)
}

// bdGatewayTokensLine names the Secret the gateway reads its tokens from. It is a
// note like daemonBdGatewayTokenLine: the operator creates the Secret before the
// apply, and the render neither creates it nor reads a token.
func bdGatewayTokensLine(secret string) string {
	return fmt.Sprintf("the bd gateway reads its tokens from Secret %s: create it yourself before the apply; this render does not create it or read a token", secret)
}

// inClusterBdGatewayURL is the gateway's Service URL in namespace. The daemon and,
// with --dashboard, the dashboard are pointed at it when no URL flag names another.
func inClusterBdGatewayURL(namespace string) string {
	return fmt.Sprintf("http://%s.%s.svc:%d", k8sdaemon.BdGatewayName, namespace, k8sdaemon.BdGatewayPort)
}

// inClusterBdGatewayPushURL is the push Service's URL in namespace, which the
// pusher in the daemon and, with --dashboard, in the dashboard is pointed at.
func inClusterBdGatewayPushURL(namespace string) string {
	return fmt.Sprintf("http://%s.%s.svc:%d", k8sdaemon.BdGatewayPushName, namespace, k8sdaemon.BdGatewayPushPort)
}

// trackerBackupReaderLine names the reader Pod and says it is not applied with the
// rest. It is a note, like trackerBackupLine: the operator applies the reader only
// to copy a dump out, and deletes it after.
func trackerBackupReaderLine() string {
	return fmt.Sprintf("the %s Pod, the last file listed, is not applied with the rest: apply it only to copy a dump out, and delete it before the nightly run, since the claim is ReadWriteOnce", k8sdaemon.TrackerBackupReaderName)
}

// fromFileArg is one --from-file argument: the Secret key and the operator's
// file it is read from.
func fromFileArg(key, path string) string {
	return "--from-file=" + shellQuote(key) + "=" + shellQuote(path)
}

// shellSafe is a path a shell reads as one word without quoting.
var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_./:@%+=,-]+$`)

// shellQuote quotes s for a POSIX shell when it holds a character the shell would
// split or expand.
func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
