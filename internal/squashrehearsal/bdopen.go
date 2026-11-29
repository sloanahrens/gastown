package squashrehearsal

import (
	"fmt"
	"os"
)

// openBD binds bd to a new scratch workspace: the configured program as its
// runner, the closed environment naming only the rehearsal target, that
// workspace as its directory, and the clock. It refuses a config naming no bd
// or no workspace, and a target or workspace it cannot write, before any write.
func openBD(c Config, env Env) (BD, error) {
	if c.BD == "" {
		return BD{}, fmt.Errorf("bd program is empty: a rehearsal without bd would check nothing")
	}
	if c.BDWorkspace == "" {
		return BD{}, fmt.Errorf("bd workspace is empty: bd would run wherever the rehearsal started")
	}
	bdEnv, err := BDEnv(c.Target, c.BDWorkspace)
	if err != nil {
		return BD{}, err
	}
	mkdir := func(dir string) error { return os.Mkdir(dir, 0o700) }
	write := func(path string, data []byte) error { return os.WriteFile(path, data, 0o600) }
	if err := WriteBDWorkspace(c.BDWorkspace, c.Target, mkdir, write); err != nil {
		return BD{}, err
	}
	return BD{Run: env.BDProgram(c.BD), Env: bdEnv, Dir: c.BDWorkspace, Now: env.Clock.Now}, nil
}
