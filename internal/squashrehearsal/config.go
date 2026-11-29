package squashrehearsal

import (
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"time"
)

// defaultMaxRuntime bounds a rehearsal when --max-runtime is not given.
const defaultMaxRuntime = 2 * time.Hour

// Config is a rehearsal's checked command line.
type Config struct {
	Target     Target
	KeepDays   int
	MaxRuntime time.Duration
	RecordPath string
	// BD is the bd program and BDWorkspace the scratch workspace a rehearsal
	// runs both against. Empty is accepted here; Execute requires them.
	BD          string
	BDWorkspace string
}

// ParseConfig parses args into a Config, refusing every value a run must not
// use. usage receives the FlagSet's help and parse errors. The command line is
// the only source: no environment variable is read.
func ParseConfig(args []string, usage io.Writer) (Config, error) {
	var cfg Config
	fs := flag.NewFlagSet("gt-squash-rehearse", flag.ContinueOnError)
	fs.SetOutput(usage)
	fs.StringVar(&cfg.Target.Addr, "addr", "", "rehearsal Dolt server as host:port")
	fs.StringVar(&cfg.Target.Database, "database", "", "database to rehearse")
	fs.StringVar(&cfg.Target.Token, "token", "", "rehearsal server's access token")
	fs.IntVar(&cfg.KeepDays, "keep-days", 7, "days of squash history to keep")
	fs.DurationVar(&cfg.MaxRuntime, "max-runtime", defaultMaxRuntime, "wall-clock bound on the run")
	fs.StringVar(&cfg.RecordPath, "record", "", "absolute path for the timing and hash record")
	fs.StringVar(&cfg.BD, "bd", "", "absolute path to the bd program")
	fs.StringVar(&cfg.BDWorkspace, "bd-workspace", "", "absolute path to the bd scratch workspace")
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() > 0 {
		return Config{}, fmt.Errorf("unexpected positional argument %q: the command takes flags only", fs.Arg(0))
	}
	if cfg.KeepDays < 1 {
		return Config{}, fmt.Errorf("keep-days %d is below 1", cfg.KeepDays)
	}
	if cfg.MaxRuntime <= 0 {
		return Config{}, fmt.Errorf("max-runtime %s is not above 0", cfg.MaxRuntime)
	}
	// filepath.IsAbs is false for "", so one branch covers an empty path too.
	if !filepath.IsAbs(cfg.RecordPath) {
		return Config{}, fmt.Errorf("record %q is not an absolute path", cfg.RecordPath)
	}
	// Empty is accepted: Execute, in a later bead, requires both.
	if cfg.BD != "" && !filepath.IsAbs(cfg.BD) {
		return Config{}, fmt.Errorf("bd %q is not an absolute path", cfg.BD)
	}
	if cfg.BDWorkspace != "" && !filepath.IsAbs(cfg.BDWorkspace) {
		return Config{}, fmt.Errorf("bd-workspace %q is not an absolute path", cfg.BDWorkspace)
	}
	if err := CheckTarget(cfg.Target); err != nil {
		return Config{}, err
	}
	return cfg, nil
}
