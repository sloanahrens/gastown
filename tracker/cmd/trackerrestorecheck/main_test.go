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

// fakeEnv answers getenv from vars alone, so a row never reads the host
// environment.
func fakeEnv(vars map[string]string) func(string) string {
	return func(key string) string { return vars[key] }
}

func trackerEnv() func(string) string {
	return fakeEnv(map[string]string{"TRACKER_DSN": "postgres://tracker@db/postgres?sslmode=disable"})
}

func TestRestoreCheckRestoresAndDrops(t *testing.T) {
	t.Parallel()
	dump, r, out := dumpFile(t), &fakeRunner{}, &strings.Builder{}
	read := func(context.Context, string) error { return nil }
	if err := restoreCheck(context.Background(), "postgres://tracker@db/postgres?sslmode=disable", dump, "", out, r, read); err != nil {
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
	err := restoreCheck(context.Background(), "postgres://tracker:s3cr3t@db/postgres?sslmode=disable", dumpFile(t), "", out, r, nil)
	if err == nil || !strings.Contains(err.Error(), "restore ") || strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("restoreCheck = %v, want a restore failure without the password", err)
	}
	if out.Len() != 0 || r.cmds[len(r.cmds)-1] != "dropdb" {
		t.Errorf("stdout = %q, commands %v: want no stdout and a drop", out.String(), r.cmds)
	}
}

func TestRunRefusesAnUnknownFlag(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{}
	err := run(context.Background(), []string{"-nope"}, trackerEnv(), &strings.Builder{}, &strings.Builder{}, r, nil)
	if err == nil {
		t.Fatal("run accepted -nope, want a flag error")
	}
	if len(r.cmds) != 0 {
		t.Errorf("commands = %v, want none after a refused flag", r.cmds)
	}
}

func TestRunRefusesAMissingDump(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{}
	err := run(context.Background(), nil, trackerEnv(), &strings.Builder{}, &strings.Builder{}, r, nil)
	if err == nil || !strings.Contains(err.Error(), "-dump is empty") {
		t.Errorf("run = %v, want a refusal naming -dump", err)
	}
	if len(r.cmds) != 0 {
		t.Errorf("commands = %v, want none without a dump", r.cmds)
	}
}

func TestRunRefusesAMissingDSN(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{}
	err := run(context.Background(), []string{"-dump", dumpFile(t)}, fakeEnv(nil), &strings.Builder{}, &strings.Builder{}, r, nil)
	if err == nil || !strings.Contains(err.Error(), "TRACKER_DSN is not set") {
		t.Errorf("run = %v, want a refusal naming TRACKER_DSN", err)
	}
	if len(r.cmds) != 0 {
		t.Errorf("commands = %v, want none without a DSN", r.cmds)
	}
}

func TestRunUsesPgBin(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{}
	read := func(context.Context, string) error { return nil }
	args := []string{"-dump", dumpFile(t), "-pg-bin", "/opt/pg"}
	if err := run(context.Background(), args, trackerEnv(), &strings.Builder{}, &strings.Builder{}, r, read); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(r.argv) == 0 {
		t.Fatal("no client command ran, want the -pg-bin commands")
	}
	for _, argv := range r.argv {
		if !strings.HasPrefix(argv[0], "/opt/pg/") {
			t.Errorf("command %q is not under -pg-bin /opt/pg", argv[0])
		}
	}
}
