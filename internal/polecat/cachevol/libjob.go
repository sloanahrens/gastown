package cachevol

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode"
)

const (
	// DefaultLibraryJobName is the library Job's name when the input names none.
	DefaultLibraryJobName = "gt-cache-libs"
	// LibraryModulePrefix is the module path prefix of the town's published Go libraries.
	LibraryModulePrefix = "gt.local/"
	// LibraryJobDeadlineSeconds caps the fill: a stalled proxy fails the Job, not the claim.
	LibraryJobDeadlineSeconds = 900
	// LibraryVersionsAnnotation is the Job metadata annotation holding the key of the version listing
	// the Job was applied for, so the daemon can tell from the cluster alone whether a completed Job
	// is current.
	LibraryVersionsAnnotation = "gt.dev/library-versions"
)

// libraryVersionsKeyRE is the form of a version-listing key: a lowercase hex digest.
var libraryVersionsKeyRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// LibraryJobInput is what the library Job is built from: the Go module proxy URL and the gt.local/ modules.
type LibraryJobInput struct {
	Name, Namespace, Image, ClaimName string
	NodeSelector                      map[string]string
	Tolerations                       []Toleration
	Proxy                             string
	Modules                           []string
	// VersionsKey is the key of the version listing this fill was applied for; empty adds no
	// annotation.
	VersionsKey string
}

// BuildLibraryJob returns the Job that fills the claim with every published version of the modules, or
// the reason it cannot be rendered. The fill runs as SeedUserID, the identity a sandbox reads the claim as.
func BuildLibraryJob(in LibraryJobInput) (*SeedJob, error) {
	name := in.Name
	if name == "" {
		name = DefaultLibraryJobName
	}
	if !validDNS1123Label(name) {
		return nil, fmt.Errorf("the library Job name %q: want a DNS-1123 label of at most 63 characters", name)
	}
	if in.Namespace != "" && !validDNS1123Label(in.Namespace) {
		return nil, fmt.Errorf("the library Job namespace %q: want a DNS-1123 label of at most 63 characters", in.Namespace)
	}
	if !validImage(in.Image) {
		return nil, fmt.Errorf("the library Job image %q: want an image reference such as gastown-polecat:dev", in.Image)
	}
	if !validDNS1123Label(in.ClaimName) {
		return nil, fmt.Errorf("the library Job claim %q: want a DNS-1123 label of at most 63 characters", in.ClaimName)
	}
	if err := checkLibraryProxy(in.Proxy); err != nil {
		return nil, err
	}
	if err := checkLibraryModules(in.Modules); err != nil {
		return nil, err
	}
	if in.VersionsKey != "" && !libraryVersionsKeyRE.MatchString(in.VersionsKey) {
		return nil, fmt.Errorf("the library Job versions key %q: want 64 lowercase hex digits", in.VersionsKey)
	}
	args := []string{"--root", SeedCacheRoot, "--proxy", in.Proxy}
	for _, m := range in.Modules {
		args = append(args, "--module", m)
	}
	libs := Container{
		Name:            "libs",
		Image:           in.Image,
		ImagePullPolicy: PullPolicyFor(in.Image),
		Command:         []string{HelperPath, "seed-libs"},
		Args:            args,
		VolumeMounts:    []VolumeMount{{Name: "cache", MountPath: SeedCacheRoot}},
	}
	claim := &PersistentVolumeClaimRef{ClaimName: in.ClaimName}
	meta := ObjectMeta{Name: name, Namespace: in.Namespace, Labels: libraryLabels()}
	if in.VersionsKey != "" {
		meta.Annotations = map[string]string{LibraryVersionsAnnotation: in.VersionsKey}
	}
	return &SeedJob{
		APIVersion: "batch/v1",
		Kind:       "Job",
		Metadata:   meta,
		Spec: JobSpec{
			// A failed fill reports itself in the log; a retry would fetch the same modules again.
			BackoffLimit:          int32Ptr(0),
			ActiveDeadlineSeconds: int64Ptr(LibraryJobDeadlineSeconds),
			Template: PodTemplate{
				Metadata: TemplateMeta{Labels: libraryLabels()},
				Spec: PodSpec{
					RestartPolicy:   "Never",
					NodeSelector:    in.NodeSelector,
					Tolerations:     in.Tolerations,
					SecurityContext: &PodSecurityContext{RunAsUser: int64Ptr(SeedUserID), RunAsGroup: int64Ptr(SeedUserID)},
					Containers:      []Container{libs},
					Volumes:         []Volume{{Name: "cache", PersistentVolumeClaim: claim}},
				},
			},
		},
	}, nil
}

// checkLibraryProxy refuses a proxy that is not http or https, or carries a user or password; its
// errors never quote raw.
func checkLibraryProxy(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return errors.New("the library Job proxy is empty: the helper fetches the modules from a Go module proxy")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("the library Job proxy is not an http or https URL")
	}
	if u.User != nil {
		return errors.New("the library Job proxy carries a user or password: the helper fetches without credentials")
	}
	return nil
}

// checkLibraryModules refuses an empty set, and a module that is not a clean path under
// LibraryModulePrefix or holds whitespace or "@".
func checkLibraryModules(modules []string) error {
	if len(modules) == 0 {
		return errors.New("the library Job names no module, so it would fill nothing")
	}
	for _, m := range modules {
		if !strings.HasPrefix(m, LibraryModulePrefix) || path.Clean(m) != m ||
			strings.ContainsFunc(m, unicode.IsSpace) || strings.Contains(m, "@") {
			return fmt.Errorf("the library Job module %q: want a clean path under %s with no whitespace or @", m, LibraryModulePrefix)
		}
	}
	return nil
}

// libraryLabels mark the library Job and its pod; TrimSelector does not match them.
func libraryLabels() map[string]string {
	return map[string]string{"app.kubernetes.io/name": "polecat-cache-libs", "app.kubernetes.io/managed-by": "gt"}
}
