package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
)

// renderFlagsRelPath is where a live render leaves its flags, relative to the
// town's gastown directory: beside imagevalues' values file, so both describe
// the same running pair. The town's own gastown directory is not the tracked
// repo, so no host path (a config directory, a URL) lands in a file git sees.
const renderFlagsRelPath = "deploy/values/render-flags.json"

// renderFlagsSbxFileName is gt-sbx's recorded-flags file, beside the control's.
const renderFlagsSbxFileName = "render-flags-gt-sbx.json"

// renderFlagsPathIn is the recorded-flags file's path under townRoot, the one
// place its location is resolved: the render writes it and the replay reads it
// through this function, so the two cannot disagree, as imagevalues.PathIn is
// for the values file.
func renderFlagsPathIn(townRoot string) string {
	return filepath.Join(townRoot, "gastown", renderFlagsRelPath)
}

// renderFlagsSbxPathIn is gt-sbx's recorded-flags file under townRoot, beside
// the control one. It returns the path alone: gt-sbx is a known cluster, so
// there is no name here the caller could pass that would fail to resolve.
func renderFlagsSbxPathIn(townRoot string) string {
	return filepath.Join(filepath.Dir(renderFlagsPathIn(townRoot)), renderFlagsSbxFileName)
}

// renderFlagsPathFor is cluster's recorded-flags path under townRoot. Any
// cluster other than the two known ones, the empty one included, is an error.
func renderFlagsPathFor(townRoot, cluster string) (string, error) {
	switch cluster {
	case clusterControl:
		return renderFlagsPathIn(townRoot), nil
	case clusterSbx:
		return renderFlagsSbxPathIn(townRoot), nil
	default:
		return "", fmt.Errorf("no recorded render flags file for cluster %q: the known clusters are %s and %s", cluster, clusterControl, clusterSbx)
	}
}

// recordedFlagsNote names the recorded render flags file at path and when it
// was last written, so that a command reading a stale file shows which file it
// read and how old it was instead of reporting that file's flags as current.
//
// stat is the only input: the function reads no clock and no file. It returns
// one line without a newline, and a file whose modification time cannot be
// read is reported in that line rather than returned as an error.
func recordedFlagsNote(path string, stat func(string) (fs.FileInfo, error)) string {
	info, err := stat(path)
	if err != nil {
		return fmt.Sprintf("recorded render flags: %s, modified time unreadable: %v", path, err)
	}
	return fmt.Sprintf("recorded render flags: %s, modified %s", path, info.ModTime().UTC().Format(time.RFC3339))
}

// renderFlagsRecord is the typed file: the flags of `gt town cluster render`
// as they were last given to a live render, one JSON field per flag. It is a
// separate type from clusterRenderFlags so the file's schema is explicit and
// the flag struct stays free of tags.
//
// Every field of clusterRenderFlags that names a flag has a field here of the
// same name and type, apart from the two retired Mac-directory flags;
// TestRenderFlagsRecordCoversTheFlagStruct fails until a newly added flag is
// recorded or named there as deliberately not recorded.
type renderFlagsRecord struct {
	Dir                           string `json:"dir"`
	Out                           string `json:"out"`
	Namespace                     string `json:"namespace"`
	Rehearsal                     bool   `json:"rehearsal"`
	CPU                           string `json:"cpu"`
	CPURequest                    string `json:"cpu_request"`
	Memory                        string `json:"memory"`
	HostGateway                   string `json:"host_gateway"`
	ConfirmStopped                bool   `json:"confirm_container_stopped"`
	WithHelper                    bool   `json:"with_helper"`
	ProxyImage                    string `json:"proxy_image"`
	GatewayProxyCPU               string `json:"gateway_proxy_cpu,omitempty"`
	RegistryProxyCPU              string `json:"registry_proxy_cpu,omitempty"`
	PolecatImage                  string `json:"polecat_image"`
	PeopleEaterImage              string `json:"people_eater_image,omitempty"`
	ConfigDir                     string `json:"config_dir"`
	OpenShellConfigDir            string `json:"openshell_config_dir"`
	ForgeHost                     string `json:"forge_host"`
	DoltBackupHostPath            string `json:"dolt_backup_host_path"`
	TownStateBackupHostPath       string `json:"town_state_backup_host_path,omitempty"`
	CloudReportsHostPath          string `json:"cloud_reports_host_path,omitempty"`
	CloudReleasesHostPath         string `json:"cloud_releases_host_path,omitempty"`
	Dashboard                     bool   `json:"dashboard"`
	BdGatewayServicePolicyApplied bool   `json:"bd_gateway_service_policy_applied"`
	BdGatewayURL                  string `json:"bd_gateway_url"`
	BdGatewayTokenSecret          string `json:"bd_gateway_token_secret"`
	// omitempty: a record without the key still loads in a build that predates the flag.
	BdGatewayDoltCredentialSecret string `json:"bd_gateway_dolt_credential_secret,omitempty"`
	// omitempty: a record without the key still loads in a build that predates the flag.
	BdGatewayDoltSQLCredentialSecret string `json:"bd_gateway_dolt_sql_credential_secret,omitempty"`
	// omitempty: a record without the key still loads in a build that predates the flag.
	BdGatewayRequireDoltSQLCredential bool `json:"bd_gateway_require_dolt_sql_credential,omitempty"`
	// omitempty: a record without the key still loads in a build that predates the flag.
	BdGatewayReservedActorsSecret string `json:"bd_gateway_reserved_actors_secret,omitempty"`
	BdGatewayTrackerTokenSecret   string `json:"bd_gateway_tracker_token_secret,omitempty"`
	BdGatewayMaxConcurrent        int    `json:"bd_gateway_max_concurrent"`
	BdGatewayHeapProfileBytes     int    `json:"bd_gateway_heap_profile_bytes"`
	BdGatewayReplicas             int    `json:"bd_gateway_replicas"`
	BdGatewayCPURequest           string `json:"bd_gateway_cpu_request"`
	BdGatewayMemoryRequest        string `json:"bd_gateway_memory_request"`
	BdGatewayMemoryLimit          string `json:"bd_gateway_memory_limit"`
	BdGatewayGoMemLimit           string `json:"bd_gateway_gomemlimit"`
	// omitempty: a record without the bd_gateway_child_memory_limit key still loads in a build that predates the flag.
	// A set value is still written and needs a deployer gt that knows the key (the older pinned build refuses a
	// recorded 512MiB), so the deployer re-pin must come before the first non-empty record.
	BdGatewayChildMemoryLimit string `json:"bd_gateway_child_memory_limit,omitempty"`
	DashboardCPURequest       string `json:"dashboard_cpu_request"`
	// omitempty: a record without the key still loads in a build that predates the flag.
	DashboardMemoryRequest string `json:"dashboard_memory_request,omitempty"`
	Tracker                bool   `json:"tracker"`
	TrackerDSNSecret       string `json:"tracker_dsn_secret"`
	TrackerBackup          bool   `json:"tracker_backup"`
	TrackerBackupImage     string `json:"tracker_backup_image"`
	// omitempty: a record without the key still loads in a build that predates the flag.
	TrackerBackupHostPath    string `json:"tracker_backup_host_path,omitempty"`
	NoDaemonTrackerURL       bool   `json:"no_daemon_tracker_url,omitempty"`
	DaemonTrackerTokenSecret string `json:"daemon_tracker_token_secret,omitempty"`
	DaemonBdGatewayURL       string `json:"daemon_bd_gateway_url"`
	IncludeStatic            bool   `json:"include_static"`
	// Cluster is the cluster the render was for. A record written before it was
	// recorded has no key here and reads as the control render (renderFlagsFile).
	Cluster string `json:"cluster"`
	// The gt-sbx render's three paths. A control record carries none of them.
	SbxManifests string `json:"sbx_manifests,omitempty"`
	SbxChart     string `json:"sbx_chart,omitempty"`
	SbxValues    string `json:"sbx_values,omitempty"`
	// MountedSecrets is the --mounted-secrets list as given. The tag has no
	// omitempty, so a nil list writes null and an empty list writes [].
	MountedSecrets []string `json:"mounted_secrets"`
	// MountedSecretsGiven is whether the flag was named at all, written apart
	// from the list so an explicit empty list replays as given without relying
	// on the list's nil-ness.
	MountedSecretsGiven bool `json:"mounted_secrets_given"`
}

// renderFlagsFile is the record as the file's JSON decodes into it. Its cap, heap
// profile, replica and cluster fields shadow the record's own fields of the same
// keys, so an absent key is nil rather than the zero the record's field would read it as
// (loadRenderFlags).
type renderFlagsFile struct {
	renderFlagsRecord
	BdGatewayHeapProfileBytes *int `json:"bd_gateway_heap_profile_bytes"`

	BdGatewayMaxConcurrent *int    `json:"bd_gateway_max_concurrent"`
	BdGatewayReplicas      *int    `json:"bd_gateway_replicas"`
	Cluster                *string `json:"cluster"`
	MountedSecretsGiven    *bool   `json:"mounted_secrets_given"`
	// The two retired Mac-directory flags. A file written before the
	// mounts were removed still carries their keys; they are decoded here only so
	// DisallowUnknownFields reads the record instead of refusing it, and their
	// values are dropped rather than replayed.
	DashboardClaudeDir json.RawMessage `json:"dashboard_claude_dir"`
	DaemonClaudeDir    json.RawMessage `json:"daemon_claude_dir"`
}

// record is f as the file holds it.
func (f clusterRenderFlags) record() renderFlagsRecord {
	return renderFlagsRecord{
		Dir:                               f.dir,
		Out:                               f.out,
		Namespace:                         f.namespace,
		Rehearsal:                         f.rehearsal,
		CPU:                               f.cpu,
		CPURequest:                        f.cpuRequest,
		Memory:                            f.memory,
		HostGateway:                       f.hostGateway,
		ConfirmStopped:                    f.confirmStopped,
		WithHelper:                        f.withHelper,
		ProxyImage:                        f.proxyImage,
		GatewayProxyCPU:                   f.gatewayProxyCPU,
		RegistryProxyCPU:                  f.registryProxyCPU,
		PolecatImage:                      f.polecatImage,
		PeopleEaterImage:                  f.peopleEaterImage,
		ConfigDir:                         f.configDir,
		OpenShellConfigDir:                f.openShellConfigDir,
		ForgeHost:                         f.forgeHost,
		DoltBackupHostPath:                f.doltBackupHostPath,
		TownStateBackupHostPath:           f.townStateBackupHostPath,
		CloudReportsHostPath:              f.cloudReportsHostPath,
		CloudReleasesHostPath:             f.cloudReleasesHostPath,
		Dashboard:                         f.dashboard,
		BdGatewayServicePolicyApplied:     f.bdGatewayServicePolicyApplied,
		BdGatewayURL:                      f.bdGatewayURL,
		BdGatewayTokenSecret:              f.bdGatewayTokenSecret,
		BdGatewayDoltCredentialSecret:     f.bdGatewayDoltCredentialSecret,
		BdGatewayDoltSQLCredentialSecret:  f.bdGatewayDoltSQLCredentialSecret,
		BdGatewayRequireDoltSQLCredential: f.bdGatewayRequireDoltSQLCredential,
		BdGatewayReservedActorsSecret:     f.bdGatewayReservedActorsSecret,
		BdGatewayTrackerTokenSecret:       f.bdGatewayTrackerTokenSecret,
		BdGatewayMaxConcurrent:            f.bdGatewayMaxConcurrent,
		BdGatewayHeapProfileBytes:         f.bdGatewayHeapProfileBytes,
		BdGatewayReplicas:                 f.bdGatewayReplicas,
		BdGatewayCPURequest:               f.bdGatewayCPURequest,
		BdGatewayMemoryRequest:            f.bdGatewayMemoryRequest,
		BdGatewayMemoryLimit:              f.bdGatewayMemoryLimit,
		BdGatewayGoMemLimit:               f.bdGatewayGoMemLimit,
		BdGatewayChildMemoryLimit:         f.bdGatewayChildMemoryLimit,
		DashboardCPURequest:               f.dashboardCPURequest,
		DashboardMemoryRequest:            f.dashboardMemoryRequest,
		Tracker:                           f.tracker,
		TrackerDSNSecret:                  f.trackerDSNSecret,
		TrackerBackup:                     f.trackerBackup,
		TrackerBackupImage:                f.trackerBackupImage,
		TrackerBackupHostPath:             f.trackerBackupHostPath,
		NoDaemonTrackerURL:                f.noDaemonTrackerURL,
		DaemonTrackerTokenSecret:          f.daemonTrackerTokenSecret,
		DaemonBdGatewayURL:                f.daemonBdGatewayURL,
		IncludeStatic:                     f.includeStatic,
		Cluster:                           f.cluster,
		SbxManifests:                      f.sbxManifests,
		SbxChart:                          f.sbxChart,
		SbxValues:                         f.sbxValues,
		MountedSecrets:                    f.mountedSecrets,
		MountedSecretsGiven:               f.mountedSecretsGiven,
	}
}

// flags is r as the render's flags. daemonBdGatewayURLSet is not in the file:
// it records that the flag was named at all, which a recorded URL carries
// already, so a non-empty URL answers true as it does on the command line.
func (r renderFlagsRecord) flags() clusterRenderFlags {
	return clusterRenderFlags{
		dir:                               r.Dir,
		out:                               r.Out,
		namespace:                         r.Namespace,
		rehearsal:                         r.Rehearsal,
		cpu:                               r.CPU,
		cpuRequest:                        r.CPURequest,
		memory:                            r.Memory,
		hostGateway:                       r.HostGateway,
		confirmStopped:                    r.ConfirmStopped,
		withHelper:                        r.WithHelper,
		proxyImage:                        r.ProxyImage,
		gatewayProxyCPU:                   r.GatewayProxyCPU,
		registryProxyCPU:                  r.RegistryProxyCPU,
		polecatImage:                      r.PolecatImage,
		peopleEaterImage:                  r.PeopleEaterImage,
		configDir:                         r.ConfigDir,
		openShellConfigDir:                r.OpenShellConfigDir,
		forgeHost:                         r.ForgeHost,
		doltBackupHostPath:                r.DoltBackupHostPath,
		townStateBackupHostPath:           r.TownStateBackupHostPath,
		cloudReportsHostPath:              r.CloudReportsHostPath,
		cloudReleasesHostPath:             r.CloudReleasesHostPath,
		dashboard:                         r.Dashboard,
		bdGatewayServicePolicyApplied:     r.BdGatewayServicePolicyApplied,
		bdGatewayURL:                      r.BdGatewayURL,
		bdGatewayTokenSecret:              r.BdGatewayTokenSecret,
		bdGatewayDoltCredentialSecret:     r.BdGatewayDoltCredentialSecret,
		bdGatewayDoltSQLCredentialSecret:  r.BdGatewayDoltSQLCredentialSecret,
		bdGatewayRequireDoltSQLCredential: r.BdGatewayRequireDoltSQLCredential,
		bdGatewayReservedActorsSecret:     r.BdGatewayReservedActorsSecret,
		bdGatewayTrackerTokenSecret:       r.BdGatewayTrackerTokenSecret,
		bdGatewayMaxConcurrent:            r.BdGatewayMaxConcurrent,
		bdGatewayHeapProfileBytes:         r.BdGatewayHeapProfileBytes,
		bdGatewayReplicas:                 r.BdGatewayReplicas,
		bdGatewayCPURequest:               r.BdGatewayCPURequest,
		bdGatewayMemoryRequest:            r.BdGatewayMemoryRequest,
		bdGatewayMemoryLimit:              r.BdGatewayMemoryLimit,
		bdGatewayGoMemLimit:               r.BdGatewayGoMemLimit,
		bdGatewayChildMemoryLimit:         r.BdGatewayChildMemoryLimit,
		dashboardCPURequest:               r.DashboardCPURequest,
		dashboardMemoryRequest:            r.DashboardMemoryRequest,
		tracker:                           r.Tracker,
		trackerDSNSecret:                  r.TrackerDSNSecret,
		trackerBackup:                     r.TrackerBackup,
		trackerBackupImage:                r.TrackerBackupImage,
		trackerBackupHostPath:             r.TrackerBackupHostPath,
		noDaemonTrackerURL:                r.NoDaemonTrackerURL,
		daemonTrackerTokenSecret:          r.DaemonTrackerTokenSecret,
		daemonBdGatewayURL:                r.DaemonBdGatewayURL,
		daemonBdGatewayURLSet:             r.DaemonBdGatewayURL != "",
		// A file written before the flag was recorded has no key for it, and false
		// is what such a record meant: the flag's default.
		includeStatic:       r.IncludeStatic,
		cluster:             r.Cluster,
		sbxManifests:        r.SbxManifests,
		sbxChart:            r.SbxChart,
		sbxValues:           r.SbxValues,
		mountedSecrets:      r.MountedSecrets,
		mountedSecretsGiven: r.MountedSecretsGiven,
	}
}

// saveRenderFlags records f at path, atomically, creating the directory the
// file names. The file is the whole flag set: a failed write leaves the flags
// of the previous render in place rather than a partial one.
func saveRenderFlags(path string, f clusterRenderFlags) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create the directory for the recorded render flags %s: %w", path, err)
	}
	if err := atomicfile.WriteJSON(path, f.record()); err != nil {
		return fmt.Errorf("write the recorded render flags %s: %w", path, err)
	}
	return nil
}

// loadRenderFlags reads the flags recorded at path. A missing file answers
// false with no error: no live render has recorded its flags yet, which is not
// a failure. A file that exists and cannot be read or decoded is an error
// naming the path, never an absent flag set.
func loadRenderFlags(path string) (clusterRenderFlags, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return clusterRenderFlags{}, false, nil
	}
	if err != nil {
		return clusterRenderFlags{}, false, fmt.Errorf("read the recorded render flags %s: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	// A field this build does not know is refused: a record the replay drops a
	// flag from would render a different pod than the one the file describes.
	dec.DisallowUnknownFields()
	var f *renderFlagsFile
	if err := dec.Decode(&f); err != nil {
		return clusterRenderFlags{}, false, fmt.Errorf("the recorded render flags %s are refused: %w", path, err)
	}
	// A JSON null decodes into a nil pointer; a file holding null must not read
	// as a record whose every flag is empty.
	if f == nil {
		return clusterRenderFlags{}, false, fmt.Errorf("the recorded render flags %s are refused: the file holds no record", path)
	}
	if err := dec.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return clusterRenderFlags{}, false, fmt.Errorf("the recorded render flags %s are refused: the file holds more than one JSON value", path)
	}
	r := f.renderFlagsRecord
	// A record written before the cap was recorded has no key for it. The flag's
	// default is what such a record meant; zero would hand the gateway its own
	// default of 8 instead.
	r.BdGatewayMaxConcurrent = defaultBdGatewayMaxConcurrent
	if f.BdGatewayMaxConcurrent != nil {
		r.BdGatewayMaxConcurrent = *f.BdGatewayMaxConcurrent
	}
	// A record written before the heap profile threshold was recorded has no key
	// for it, and such a record meant zero, the flag's default.
	if f.BdGatewayHeapProfileBytes != nil {
		r.BdGatewayHeapProfileBytes = *f.BdGatewayHeapProfileBytes
	}
	// A record written before the replica count was recorded has no key for it, and
	// such a record meant the flag's default of one, not zero.
	r.BdGatewayReplicas = defaultBdGatewayReplicas
	if f.BdGatewayReplicas != nil {
		r.BdGatewayReplicas = *f.BdGatewayReplicas
	}
	// A record written before the cluster was recorded has no key for it, and
	// such a record is the control render, the flag's default.
	r.Cluster = clusterControl
	if f.Cluster != nil {
		r.Cluster = *f.Cluster
	}
	// A record written by the build that recorded the list but not the given
	// bit has no key for it. A non-nil list in such a record is an explicit
	// empty list or a named list, so the flag was given: the list's nil-ness is
	// the only evidence there is.
	r.MountedSecretsGiven = r.MountedSecrets != nil
	if f.MountedSecretsGiven != nil {
		r.MountedSecretsGiven = *f.MountedSecretsGiven
	}
	return r.flags(), true, nil
}
