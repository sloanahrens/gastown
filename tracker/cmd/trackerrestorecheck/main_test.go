package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeRunner records each client command by base name and fails those in fail.
type fakeRunner struct {
	cmds []string
	argv [][]string
	fail map[string]error
}

func (f *fakeRunner) Run(_ context.Context, argv, _ []string) error {
	f.cmds = append(f.cmds, filepath.Base(argv[0]))
	f.argv = append(f.argv, argv)
	return f.fail[f.cmds[len(f.cmds)-1]]
}

func dumpFile(t *testing.T) string {
	path := filepath.Join(t.TempDir(), "2026-10-28.dump")
	if err := os.WriteFile(path, []byte("dump"), 0o600); err != nil {
		t.Fatalf("write dump: %v", err)
	}
	return path
}

func TestRestoreCheckRestoresAndDrops(t *testing.T) {
	t.Parallel()
	dump, r, out := dumpFile(t), &fakeRunner{}, &strings.Builder{}
	read := func(context.Context, string) error { return nil }
	if err := restoreCheck(context.Background(), "postgres://tracker@db/postgres?sslmode=disable", dump, out, r, read); err != nil {
		t.Fatalf("restoreCheck: %v", err)
	}
	if got := strings.Join(r.cmds, " "); got != "createdb pg_restore dropdb" {
		t.Errorf("commands = %q, want createdb pg_restore dropdb", got)
	}
	if last := r.argv[1][len(r.argv[1])-1]; last != dump {
		t.Errorf("pg_restore last argument = %q, want %q", last, dump)
	}
	if want := "restore check passed: " + dump + " restored into a scratch database, read back and dropped\n"; out.String() != want {
		t.Errorf("stdout = %q, want %q", out.String(), want)
	}
}

func TestRestoreCheckReportsAFailedRestore(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{fail: map[string]error{"pg_restore": errors.New("exit status 1")}}
	out := &strings.Builder{}
	err := restoreCheck(context.Background(), "postgres://tracker:s3cr3t@db/postgres?sslmode=disable", dumpFile(t), out, r, nil)
	if err == nil || !strings.Contains(err.Error(), "restore ") || strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("restoreCheck = %v, want a restore failure without the password", err)
	}
	if out.Len() != 0 || r.cmds[len(r.cmds)-1] != "dropdb" {
		t.Errorf("stdout = %q, commands %v: want no stdout and a drop", out.String(), r.cmds)
	}
}
