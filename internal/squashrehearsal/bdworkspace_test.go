package squashrehearsal

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestSquashRehearseBDWorkspace: WriteBDWorkspace writes the target's files
// and creates nothing once refused.
func TestSquashRehearseBDWorkspace(t *testing.T) {
	t.Parallel()
	const dir = "/scratch/ws"
	beads := filepath.Join(dir, ".beads")
	metaPath, cfgPath := filepath.Join(beads, "metadata.json"), filepath.Join(beads, "config.yaml")
	valid := Target{Addr: "127.0.0.1:4406", Database: "rehearsal_1", Token: "abcdefgh"}
	cases := []struct {
		name       string
		target     Target
		failAt     int
		wantErr    string
		wantMkdirs []string
		wantWrites []string
	}{
		{name: "writes the workspace", target: valid, wantMkdirs: []string{dir, beads}, wantWrites: []string{metaPath, cfgPath}},
		{name: "unsplittable address", target: Target{Addr: "127.0.0.1"}, wantErr: "is not host:port"},
		{name: "port not a number", target: Target{Addr: "127.0.0.1:dolt"}, wantErr: "is not a number"},
		{name: "live port", target: Target{Addr: "127.0.0.1:3307", Database: "rehearsal_1", Token: "abcdefgh"}, wantErr: "is the live server's port"},
		{name: "mkdir dir fails", target: valid, failAt: 1, wantErr: "create workspace directory"},
		{name: "mkdir beads fails", target: valid, failAt: 2, wantErr: "create .beads directory", wantMkdirs: []string{dir}},
		{name: "write metadata fails", target: valid, failAt: 3, wantErr: "write bd metadata", wantMkdirs: []string{dir, beads}},
		{name: "write config fails", target: valid, failAt: 4, wantErr: "write bd config", wantMkdirs: []string{dir, beads}, wantWrites: []string{metaPath}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mkdirs, writes []string
			var contents []string
			n := 0
			mkdir := func(p string) error {
				n++
				if n == tc.failAt {
					return errors.New("refused")
				}
				mkdirs = append(mkdirs, p)
				return nil
			}
			write := func(p string, data []byte) error {
				n++
				if n == tc.failAt {
					return errors.New("refused")
				}
				writes = append(writes, p)
				contents = append(contents, string(data))
				return nil
			}
			err := WriteBDWorkspace(dir, tc.target, mkdir, write)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("WriteBDWorkspace() = %v, want nil", err)
				}
				wantMeta := `{"backend":"dolt","database":"dolt","dolt_database":"rehearsal_1","dolt_mode":"server","dolt_server_host":"127.0.0.1","dolt_server_port":4406}`
				if len(contents) != 2 || contents[0] != wantMeta || contents[1] != "dolt.auto-start: false\ndolt.auto-push: false\n" {
					t.Fatalf("files = %q, want %s and auto start and push off", contents, wantMeta)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("WriteBDWorkspace() = %v, want error containing %q", err, tc.wantErr)
			}
			if !slices.Equal(mkdirs, tc.wantMkdirs) || !slices.Equal(writes, tc.wantWrites) {
				t.Fatalf("mkdirs %q, writes %q; want %q, %q", mkdirs, writes, tc.wantMkdirs, tc.wantWrites)
			}
		})
	}
}
