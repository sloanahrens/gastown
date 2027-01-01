package daemonimage

// devopsInputPaths is what the daemon image builds from the devops repository:
// the three commands, the packages they import, the cloud-check file staged
// beside cloudcheck, the plugin tree staged beside them, and the module files.
// TestDevopsInputPaths enforces only that the list holds the command packages,
// the cloud-check file and the plugin tree that tools.go names
// (devopsBuildPaths). The packages the commands import and the module files are
// kept by hand: when cmd/reporter, cmd/release-reporter or cmd/cloudcheck changes
// its imports, read them in the devops repository and update this list.
var devopsInputPaths = []string{
	"cmd/reporter", "cmd/release-reporter", "cmd/cloudcheck", "apps", "internal/forgeowner", "internal/ledgerdb",
	"internal/runnerlive", "pkg/appregistry", "pkg/manifest", "pkg/patrol", "pkg/releasebot", "ops/cloud-check.apps", "ops/plugins", "go.mod", "go.sum",
	"internal/workflowdrift", "internal/release", "internal/gcpnames", "proof/phase3-gke", "proof/internal/recordcheck",
}

// cloudCheckInputPaths is what the devops cloud check is built from: a devops
// landing on one of these files a pin refresh at once. Each is also in
// devopsInputPaths.
var cloudCheckInputPaths = []string{
	"cmd/cloudcheck", "ops/cloud-check.apps", "apps", "internal/workflowdrift", "internal/forgeowner", "internal/release", "internal/gcpnames",
	"pkg/appregistry", "pkg/manifest", "pkg/releasebot", "pkg/patrol", "proof/phase3-gke", "proof/internal/recordcheck",
}

// PinCloudCheckInputPaths returns cloudCheckInputPaths for devops and nil for
// every other source, so bd, om and hm are never counted against it.
func PinCloudCheckInputPaths(name string) []string {
	if name == "devops" {
		return cloudCheckInputPaths
	}
	return nil
}

// PinInputPaths returns the repository paths the image builds the named pin
// from, and nil for a source it builds from its whole repository: bd, om, hm and
// any name it does not know, which then counts every commit.
func PinInputPaths(name string) []string {
	if name == "devops" {
		return devopsInputPaths
	}
	return nil
}
