package session

import "fmt"

// SandboxRole answers a sandboxed polecat's seat as "<rig>/polecats/<polecat>"
// from its sandbox record, needing no gateway, and reports false unless the
// record reads and names both a rig and a polecat.
func SandboxRole(townRoot, sessionName string) (string, bool) {
	rec, ok, err := ReadSandboxRecord(townRoot, sessionName)
	if err != nil || !ok || rec.Rig == "" || rec.Polecat == "" {
		return "", false
	}
	return fmt.Sprintf("%s/polecats/%s", rec.Rig, rec.Polecat), true
}
