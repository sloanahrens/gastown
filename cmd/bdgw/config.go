package main

import (
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/steveyegge/gastown/internal/bdgateway"
)

// The container's paths: /ws is the workspace tree the gateway owns and
// /usr/local/bin/bd is the real bd the gateway runs. A flag overrides each, so a
// test or a Mac-side run names its own.
const (
	defaultWorkspaceRoot = "/ws"
	defaultBinary        = "/usr/local/bin/bd"
	defaultAddr          = ":7440"
	// defaultPushAddr is the push-only listener's port, a second Service the
	// cluster publishes while the pod is unready.
	defaultPushAddr = ":7441"
)

// config is the gateway's fixed settings, shared by all three modes. The names
// are this command's; the design names only the values (the design's "The
// workspace", "The compose unit" and "Environment allowlist").
type config struct {
	bd               string
	workspaceRoot    string
	home             string
	searchPath       string
	doltHost         string
	doltPort         string
	trackerURL       string
	trackerTokenFile string
	verbsPath        string
	logDir           string
	tokensDir        string
	beadPrefixes     string
	maxConcurrent    int
	// heapProfileBytes is the heap in use, in bytes, above which serve writes a
	// heap profile; 0 starts no heap watch.
	heapProfileBytes uint64
	// childMemoryLimit is each bd child's GOMEMLIMIT in bytes; 0 sets none.
	childMemoryLimit int64
	// trackerHTTPHost is the one plain-http host bd may reach; empty names none.
	trackerHTTPHost string
	// doltCredentialFile is the file bd reads its Dolt user and password from.
	doltCredentialFile string
	// doltSQLCredentialFile is the read-only file the sql verb reads its Dolt
	// user and password from; empty runs sql on doltCredentialFile.
	doltSQLCredentialFile string
	// requireDoltSQLCredential refuses start-up without doltSQLCredentialFile.
	requireDoltSQLCredential bool
	// logPerPod puts the call log in a subdirectory named for the pod, so two
	// gateway pods never append to one call.log.
	logPerPod bool
	// hostname names the pod. A test replaces it, so no real hostname is read.
	hostname func() (string, error)
}

func defaultConfig() config {
	return config{
		bd:               defaultBinary,
		workspaceRoot:    defaultWorkspaceRoot,
		home:             os.Getenv("HOME"),
		searchPath:       "/usr/local/bin:/usr/bin:/bin",
		doltHost:         "dolt",
		doltPort:         "3306",
		trackerURL:       os.Getenv("TRACKER_URL"),
		trackerTokenFile: os.Getenv("TRACKER_TOKEN_FILE"),
		trackerHTTPHost:  os.Getenv("TRACKER_ALLOW_HTTP_HOST"),
		beadPrefixes:     "gt,hq",
		maxConcurrent:    bdgateway.DefaultMaxConcurrent,
		hostname:         os.Hostname,
	}
}

// bindShared adds the flags every mode reads. A value the container supplies
// through the environment (the tracker credential, HOME) is the flag's default,
// so the environment is read once, here.
func bindShared(fs *flag.FlagSet, c *config) {
	fs.StringVar(&c.bd, "bd", c.bd, "the bd program the gateway runs")
	fs.StringVar(&c.workspaceRoot, "workspace", c.workspaceRoot, "the workspace tree's root")
	fs.StringVar(&c.home, "home", c.home, "the child's HOME")
	fs.StringVar(&c.searchPath, "path", c.searchPath, "the child's PATH")
	fs.StringVar(&c.doltHost, "dolt-host", c.doltHost, "the Dolt host the workspace resolves to")
	fs.StringVar(&c.doltPort, "dolt-port", c.doltPort, "the Dolt port the workspace resolves to")
	fs.StringVar(&c.trackerURL, "tracker-url", c.trackerURL, "the tracker endpoint, empty when the town runs none")
	fs.StringVar(&c.trackerTokenFile, "tracker-token-file", c.trackerTokenFile, "the gateway's tracker credential file")
	fs.StringVar(&c.trackerHTTPHost, "tracker-allow-http-host", c.trackerHTTPHost, "the one non-loopback host bd may reach over plain http, empty for none")
	fs.StringVar(&c.doltCredentialFile, "dolt-credential-file", c.doltCredentialFile, "the Dolt credential file bd reads its user and password from, empty for none")
	fs.StringVar(&c.doltSQLCredentialFile, "dolt-sql-credential-file", c.doltSQLCredentialFile, "the Dolt credential file the sql verb reads its user and password from, empty runs sql on the general credential")
	fs.BoolVar(&c.requireDoltSQLCredential, "require-dolt-sql-credential", c.requireDoltSQLCredential, "refuse to start without --dolt-sql-credential-file")
	fs.StringVar(&c.verbsPath, "verbs", c.verbsPath, "the verbs file (deploy/bd/verbs.json)")
	fs.StringVar(&c.logDir, "log-dir", c.logDir, "the call log's directory")
	fs.StringVar(&c.tokensDir, "tokens-dir", c.tokensDir, "the token directory")
	fs.StringVar(&c.beadPrefixes, "bead-prefixes", c.beadPrefixes, "comma-separated bead id prefixes the call log may record")
	fs.IntVar(&c.maxConcurrent, "max-concurrent", c.maxConcurrent, "the most bd processes allowed at once")
	fs.Func("heap-profile-bytes", "the heap in use, in bytes, above which serve writes a heap profile; 0 for none", func(s string) (err error) {
		if strings.HasPrefix(s, "-") {
			return fmt.Errorf("%q is negative", s)
		}
		c.heapProfileBytes, err = strconv.ParseUint(s, 10, 64)
		return err
	})
	fs.Func("child-memory-limit", "the GOMEMLIMIT each bd child runs under: bytes, or with a B, KiB, MiB, GiB or TiB suffix; 0 for none", func(s string) (err error) {
		c.childMemoryLimit, err = parseChildMemoryLimit(s)
		return err
	})
}

// parseChildMemoryLimit reads digits with an optional B, KiB, MiB, GiB or TiB
// suffix, the Go runtime's GOMEMLIMIT grammar; a sign or a fraction is refused.
func parseChildMemoryLimit(s string) (int64, error) {
	num, mul := s, int64(1)
	for _, u := range []struct {
		suffix string
		mul    int64
	}{{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}, {"B", 1}} {
		if strings.HasSuffix(s, u.suffix) {
			num, mul = strings.TrimSuffix(s, u.suffix), u.mul
			break
		}
	}
	if num == "" || strings.Trim(num, "0123456789") != "" {
		return 0, fmt.Errorf("%q is not a byte count", s)
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil || n > math.MaxInt64/mul {
		return 0, fmt.Errorf("%q is out of range", s)
	}
	return n * mul, nil
}

// require fails when one of the named settings is empty, naming the flag, so a
// missing mount is a startup error rather than a default the operator never
// chose. trackerURL is allowed to be empty: the town may run no tracker.
func (c config) require(names ...string) error {
	for _, name := range names {
		var value string
		switch name {
		case "tokens-dir":
			value = c.tokensDir
		case "verbs":
			value = c.verbsPath
		case "log-dir":
			value = c.logDir
		case "workspace":
			value = c.workspaceRoot
		case "bd":
			value = c.bd
		case "home":
			value = c.home
		default:
			return fmt.Errorf("bdgw: unknown setting %q", name)
		}
		if value == "" {
			return fmt.Errorf("--%s is required", name)
		}
	}
	return nil
}

// prefixes splits the bead id prefixes for the call log. At least one is
// required: the log refuses to start without them, because a word that looks
// like a bead id but is not one would otherwise be recorded.
func (c config) prefixes() []string {
	var out []string
	for _, p := range strings.Split(c.beadPrefixes, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// options is the executor's settings: the one place a config value becomes an
// Options field.
func (c config) options() bdgateway.Options {
	return bdgateway.Options{
		Binary:                   c.bd,
		WorkspaceRoot:            c.workspaceRoot,
		Home:                     c.home,
		Path:                     c.searchPath,
		DoltHost:                 c.doltHost,
		DoltPort:                 c.doltPort,
		DoltCredentialFile:       c.doltCredentialFile,
		DoltSQLCredentialFile:    c.doltSQLCredentialFile,
		RequireDoltSQLCredential: c.requireDoltSQLCredential,
		TrackerURL:               c.trackerURL,
		TrackerTokenFile:         c.trackerTokenFile,
		TrackerHTTPHost:          c.trackerHTTPHost,
		MaxConcurrent:            c.maxConcurrent,
		ChildMemoryLimit:         c.childMemoryLimit,
	}
}

// executor builds the one executor both transports run calls through. It
// refuses to start when the sql credential is required but no file names it,
// so sql never has a credential it may run on.
func (c config) executor() (*bdgateway.Executor, error) {
	if c.requireDoltSQLCredential && c.doltSQLCredentialFile == "" {
		return nil, errors.New("--require-dolt-sql-credential needs --dolt-sql-credential-file")
	}
	return bdgateway.New(c.options())
}

// callLogDir is the directory the call log is written in. With --log-per-pod it
// is a subdirectory named for the pod. A hostname that is not a plain directory
// name is refused, never replaced by the shared directory: two pods must not
// write one call.log.
func (c config) callLogDir() (string, error) {
	if !c.logPerPod {
		return c.logDir, nil
	}
	if c.hostname == nil {
		return "", errors.New("--log-per-pod: no hostname source")
	}
	host, err := c.hostname()
	if err != nil {
		return "", fmt.Errorf("--log-per-pod: read the hostname: %w", err)
	}
	if !podDirName(host) {
		return "", fmt.Errorf("--log-per-pod: hostname %q is not a directory name (lowercase letters, digits, - and . after a letter or digit)", host)
	}
	return filepath.Join(c.logDir, host), nil
}

// podDirName reports whether a hostname is safe as one path element: it starts
// with a lowercase letter or digit, so "." and ".." cannot escape the log
// directory, and holds only lowercase letters, digits, "-" and ".".
func podDirName(host string) bool {
	if host == "" {
		return false
	}
	for i, r := range host {
		lower := r >= 'a' && r <= 'z'
		digit := r >= '0' && r <= '9'
		switch {
		case lower || digit:
		case i > 0 && (r == '-' || r == '.'):
		default:
			return false
		}
	}
	return true
}

// callLog opens the JSONL call log in the configured directory.
func (c config) callLog(policy *bdgateway.Policy) (*bdgateway.CallLog, error) {
	if c.logDir == "" {
		return nil, errors.New("--log-dir is required")
	}
	dir, err := c.callLogDir()
	if err != nil {
		return nil, err
	}
	log, err := bdgateway.NewCallLog(bdgateway.CallLogOptions{
		Dir:          dir,
		Policy:       policy,
		BeadPrefixes: c.prefixes(),
	})
	if err != nil {
		return nil, err
	}
	return log, nil
}
