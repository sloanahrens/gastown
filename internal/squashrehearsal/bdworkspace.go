package squashrehearsal

import (
	"fmt"
	"net"
	"path/filepath"
	"strconv"
)

// WriteBDWorkspace writes a bd workspace in dir naming only t, so a bd started
// there cannot reach the live server, refusing a bad target first; mkdir is the
// caller's os.Mkdir (0o700, refusing an existing dir), write os.WriteFile (0o600).
func WriteBDWorkspace(dir string, t Target, mkdir func(string) error, write func(path string, data []byte) error) error {
	host, portText, err := net.SplitHostPort(t.Addr)
	if err != nil {
		return fmt.Errorf("target address %q is not host:port", t.Addr)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return fmt.Errorf("target address %q has a port that is not a number", t.Addr)
	}
	if err := CheckTarget(t); err != nil {
		return err
	}
	beads := filepath.Join(dir, ".beads")
	if err := mkdir(dir); err != nil {
		return fmt.Errorf("create workspace directory %s: %w", dir, err)
	}
	if err := mkdir(beads); err != nil {
		return fmt.Errorf("create .beads directory %s: %w", beads, err)
	}
	metaPath := filepath.Join(beads, "metadata.json")
	// No project_id: bd then adopts the restored database's own id.
	meta := fmt.Sprintf(`{"backend":"dolt","database":"dolt","dolt_database":%q,"dolt_mode":"server","dolt_server_host":%q,"dolt_server_port":%d}`,
		t.Database, host, port)
	if err := write(metaPath, []byte(meta)); err != nil {
		return fmt.Errorf("write bd metadata %s: %w", metaPath, err)
	}
	cfgPath := filepath.Join(beads, "config.yaml")
	if err := write(cfgPath, []byte("dolt.auto-start: false\ndolt.auto-push: false\n")); err != nil {
		return fmt.Errorf("write bd config %s: %w", cfgPath, err)
	}
	return nil
}
