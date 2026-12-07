package polecatimage

import (
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/steveyegge/gastown/internal/polecat/cachevol"
)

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
			return fmt.Errorf("listing the published versions of %s: %w", module, err)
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
			if _, err := run(SeedCmd{Dir: workDir, Argv: []string{"go", "mod", "download", pinned}, Env: env, UID: -1, GID: -1}); err != nil {
				return fmt.Errorf("downloading %s: %w", pinned, err)
			}
		}
		logf("seed: %s: %d published version(s) downloaded", module, len(versions))
	}
	return nil
}
