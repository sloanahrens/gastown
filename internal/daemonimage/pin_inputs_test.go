package daemonimage

import (
	"slices"
	"strings"
	"testing"
)

// TestPinCloudCheckInputPaths: the cloud check's inputs are exactly the list the
// patrol counts, each also in the devops input list, and no other source is
// counted against them: bd, om and hm get nil.
func TestPinCloudCheckInputPaths(t *testing.T) {
	t.Parallel()
	want := []string{
		"cmd/cloudcheck", "ops/cloud-check.apps", "apps", "internal/workflowdrift", "internal/forgeowner", "internal/release", "internal/gcpnames",
		"pkg/appregistry", "pkg/manifest", "pkg/releasebot", "pkg/patrol", "proof/phase3-gke", "proof/internal/recordcheck",
	}
	if got := PinCloudCheckInputPaths("devops"); !slices.Equal(got, want) {
		t.Errorf("devops cloud check inputs = %v, want %v", got, want)
	}
	for _, p := range PinCloudCheckInputPaths("devops") {
		if !slices.Contains(devopsInputPaths, p) {
			t.Errorf("cloud check input %s is not in devopsInputPaths: a devops landing on it would not count toward the devops pin", p)
		}
	}
	for _, name := range []string{"bd", "om", "hm", "unknown"} {
		if got := PinCloudCheckInputPaths(name); got != nil {
			t.Errorf("%s cloud check inputs = %v, want nil: only devops is counted against the list", name, got)
		}
	}
}

// devopsBuildPaths are the devops paths tools.go names, which the image build
// reads: the three command packages, the cloud-check app list and the plugin
// tree. build.go names no devops path of its own; it reaches these through
// tools.go and DevopsSrc.
func devopsBuildPaths() []string {
	return []string{
		strings.TrimPrefix(DevopsReporterPackage, "./"),
		strings.TrimPrefix(ReleaseReporterPackage, "./"),
		strings.TrimPrefix(DevopsCloudCheckPackage, "./"),
		CloudCheckAppsPath,
		DevopsPluginsPath,
	}
}

// unlistedDevopsPaths returns, in order, each path devopsBuildPaths names that
// list does not cover.
func unlistedDevopsPaths(list []string) []string {
	var missing []string
	for _, p := range devopsBuildPaths() {
		if !coveredBy(list, p) {
			missing = append(missing, p)
		}
	}
	return missing
}

// TestDevopsInputPaths checks that devopsInputPaths covers every path tools.go
// builds from, and names each such path the list lacks.
func TestDevopsInputPaths(t *testing.T) {
	t.Parallel()
	without := func(drop string) []string {
		var list []string
		for _, p := range devopsInputPaths {
			if p != drop {
				list = append(list, p)
			}
		}
		return list
	}
	for _, tc := range []struct {
		name string
		list []string
		want []string
	}{
		{"the real list names nothing", devopsInputPaths, nil},
		{"a list without cmd/cloudcheck names it", without("cmd/cloudcheck"), []string{"cmd/cloudcheck"}},
		{"a list without the app list names it", without("ops/cloud-check.apps"), []string{"ops/cloud-check.apps"}},
		{"a list without the plugin tree names it", without("ops/plugins"), []string{"ops/plugins"}},
		{"an empty list names every path in order", nil, []string{"cmd/reporter", "cmd/release-reporter", "cmd/cloudcheck", "ops/cloud-check.apps", "ops/plugins"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantDirs(t, unlistedDevopsPaths(tc.list), tc.want)
		})
	}
}
