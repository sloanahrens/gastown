package polecatimage

import (
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/steveyegge/gastown/internal/polecat/cachevol"
)

const seedOutputTailLimit = 400

// SeedLibraries downloads every published version of each module into the claim's module cache under root.
func SeedLibraries(run SeedRunner, root, proxy, workDir string, modules []string, logf func(string, ...any)) error {
	switch {
	case root == "":
		return errors.New("SeedLibraries: no root, so there is no module cache to fill")
	case proxy == "":
		return errors.New("SeedLibraries: no proxy, so the versions could be listed from nowhere")
	case len(modules) == 0:
		return errors.New("SeedLibraries: the module list is empty, so it names no library")
	}
	env := []string{
		"GOMODCACHE=" + path.Join(root, cachevol.SeedModuleCacheDir),
		"GOPROXY=" + proxy,
		"GOPRIVATE=gt.local",
		"GONOPROXY=none",
		"GONOSUMDB=gt.local",
		"GOFLAGS=-modcacherw",
	}
	// The library Job's pod already runs as the seed user, and switching credentials from there
	// needs root, so both commands keep the pod's own user with no credential change.
	for _, module := range modules {
		out, err := run(SeedCmd{Dir: workDir, Argv: []string{"go", "list", "-m", "-versions", module}, Env: env, UID: -1, GID: -1})
		if err != nil {
			return seedFailure("listing the published versions of "+module, err, out)
		}
		// The go tool's other output may sit around the list line, so only the module's own line is read.
		var versions []string
		for _, line := range strings.Split(out, "\n") {
			if fields := strings.Fields(line); len(fields) > 0 && fields[0] == module {
				versions = fields[1:]
				break
			}
		}
		if len(versions) == 0 {
			return fmt.Errorf("%s lists no published version through the proxy", module)
		}
		for _, version := range versions {
			pinned := module + "@" + version
			out, err := run(SeedCmd{Dir: workDir, Argv: []string{"go", "mod", "download", pinned}, Env: env, UID: -1, GID: -1})
			if err != nil {
				return seedFailure("downloading "+pinned, err, out)
			}
		}
		logf("seed: %s: %d published version(s) downloaded", module, len(versions))
	}
	return nil
}

// seedFailure adds the tail of the child's output, where go names its reason, to the error.
func seedFailure(action string, err error, out string) error {
	if len(out) > seedOutputTailLimit {
		out = out[len(out)-seedOutputTailLimit:]
	}
	return fmt.Errorf("%s: %w: %s", action, err, out)
}
