package polecatimage

import (
	"flag"
	"fmt"
	"io"
	"os"
)

// seedLibsMain fills the cache under --root with each --module's published versions, listed through --proxy; exit 3 names the reason.
func seedLibsMain(args []string, stdout, stderr io.Writer, run SeedRunner) int {
	flags := flag.NewFlagSet("seed-libs", flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", defaultSeedRoot, "the shared cache claim whose module cache is filled")
	proxy := flags.String("proxy", "", "the Go module proxy the published versions are listed through")
	var modules stringList
	flags.Var(&modules, "module", "a module to seed; repeat the flag for each module")
	if err := flags.Parse(args); err != nil {
		return 3
	}
	dir, err := os.MkdirTemp("", "seed-libs.")
	if err == nil {
		defer func() { _ = os.RemoveAll(dir) }()
		err = SeedLibraries(run, *root, *proxy, dir, modules, outLogf(stdout))
	}
	if err != nil {
		fmt.Fprintf(stderr, "seed-libs: %v\n", err)
		return 3
	}
	return 0
}
