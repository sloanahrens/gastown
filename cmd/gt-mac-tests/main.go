// Command gt-mac-tests runs the Mac test list for one rolled commit.
package main

import (
	"context"
	"os"

	"github.com/steveyegge/gastown/internal/mactests"
)

func main() {
	os.Exit(mactests.Main(context.Background(), os.Args[1:], os.Stderr, mactests.ExecRunner))
}
