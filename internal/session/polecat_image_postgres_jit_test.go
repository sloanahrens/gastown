package session

import (
	"path"
	"strings"
	"testing"
)

// postgresInstallInstruction returns the Dockerfile's one RUN that installs
// PostgreSQL from the PGDG repository.
func postgresInstallInstruction(t *testing.T) string {
	t.Helper()
	var found []string
	for _, in := range dockerfileInstructions(t) {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, "apt-get install") &&
			strings.Contains(in, "postgresql-${PG_MAJOR}") {
			found = append(found, in)
		}
	}
	if len(found) != 1 {
		t.Fatalf("deploy/polecat/Dockerfile has %d RUN instructions that install postgresql-${PG_MAJOR}, want 1: %q", len(found), found)
	}
	return found[0]
}

// TestPolecatImagePostgresJitOffWrittenByInstallRun pins that the postgres
// install RUN makes jit = off the image's PostgreSQL default: the conf.d
// directory is created and the setting written into it in that same RUN, so
// the default arrives with the package and needs no later layer (gt-gays5j).
// Mutation: drop the printf or the conf.d directory, or write a different
// setting, and this goes red.
func TestPolecatImagePostgresJitOffWrittenByInstallRun(t *testing.T) {
	t.Parallel()
	install := postgresInstallInstruction(t)
	for _, want := range []string{
		"mkdir -p /etc/apt/keyrings /etc/postgresql-common /etc/postgresql/${PG_MAJOR}/main/conf.d",
		"'jit = off\\n' > /etc/postgresql/${PG_MAJOR}/main/conf.d/jit.conf",
	} {
		if !strings.Contains(install, want) {
			t.Errorf("the postgres install RUN lacks %q:\n%s", want, install)
		}
	}
}

// TestPolecatImagePostgresJitOffOnlyInInstallRun pins that no RUN other than
// the postgres install writes the jit = off default: a later RUN would add a
// layer for a line the install layer already carries (gt-gays5j).
// Mutation: move the printf into its own RUN and this goes red.
func TestPolecatImagePostgresJitOffOnlyInInstallRun(t *testing.T) {
	t.Parallel()
	install := postgresInstallInstruction(t)
	for _, in := range dockerfileInstructions(t) {
		if !strings.HasPrefix(in, "RUN ") || in == install {
			continue
		}
		if strings.Contains(in, "jit = off") {
			t.Errorf("RUN %q writes jit = off outside the postgres install RUN", in)
		}
	}
}

// llvmRemovalGlob returns the glob of the postgres install RUN's loop that
// removes libLLVM. It fails unless the loop resolves each match with readlink -f
// before the rm, so a symlink's target is deleted too and cannot stay.
func llvmRemovalGlob(t *testing.T, instr string) string {
	t.Helper()
	at := strings.Index(instr, "&& for ")
	if at < 0 {
		t.Fatalf("the postgres install RUN has no loop over the libLLVM files, so the library stays in the layer: %q", instr)
	}
	start := at + len("&& ")
	end := strings.Index(instr[start:], "done")
	if end < 0 {
		t.Fatalf("the libLLVM loop is not closed by done: %q", instr)
	}
	loop := instr[start : start+end]
	head, body, ok := strings.Cut(loop, "; do ")
	if !ok {
		t.Fatalf("the libLLVM loop has no `; do` body: %q", loop)
	}
	fields := strings.Fields(head)
	if len(fields) != 4 || fields[0] != "for" || fields[2] != "in" {
		t.Fatalf("the libLLVM loop header is not `for <name> in <glob>`: %q", head)
	}
	lib := fields[1]
	want := `rm -f "$(readlink -f "$` + lib + `")" "$` + lib + `"`
	if !strings.Contains(body, want) {
		t.Fatalf("the libLLVM loop body does not remove %q, so a symlink's target stays: %q", want, body)
	}
	return fields[3]
}

// recursiveRemoval reports whether instr's rm commands remove target with a
// flag that makes rm delete a directory (rm without -r refuses one). Every
// operand of an rm counts, so `rm -rf a b c d` removes all four; a token after
// a shell separator (`;`, `|` or `&`) is a new command's word, not an operand.
func recursiveRemoval(instr, target string) bool {
	for _, seg := range strings.FieldsFunc(instr, func(r rune) bool {
		return r == ';' || r == '|' || r == '&'
	}) {
		fields := strings.Fields(seg)
		if len(fields) < 2 || fields[0] != "rm" {
			continue
		}
		flags := ""
		i := 1
		for ; i < len(fields) && strings.HasPrefix(fields[i], "-"); i++ {
			flags += fields[i]
		}
		if !strings.ContainsAny(flags, "rR") {
			continue
		}
		for ; i < len(fields); i++ {
			if fields[i] == target {
				return true
			}
		}
	}
	return false
}

// TestPolecatImagePostgresJitFilesRemovedByInstallRun pins that the postgres
// install RUN deletes the LLVM JIT pieces the package installs (gt-d0glu1):
// libLLVM in any multiarch directory at any version with its symlink target
// resolved by readlink -f, llvmjit.so, and the bitcode directory recursively.
// Mutation: drop a removal, narrow the glob, or drop readlink -f, and this goes red.
func TestPolecatImagePostgresJitFilesRemovedByInstallRun(t *testing.T) {
	t.Parallel()
	in := postgresInstallInstruction(t)
	glob := llvmRemovalGlob(t, in)
	for _, want := range []string{
		// The measured path, its amd64 twin, and a bumped library version.
		"/usr/lib/aarch64-linux-gnu/libLLVM.so.19.1",
		"/usr/lib/x86_64-linux-gnu/libLLVM.so.19.1",
		"/usr/lib/aarch64-linux-gnu/libLLVM.so.20.1",
	} {
		ok, err := path.Match(glob, want)
		if err != nil {
			t.Fatalf("the libLLVM glob %q is not valid: %v", glob, err)
		}
		if !ok {
			t.Errorf("the libLLVM glob %q does not match %s, so the layer keeps that file", glob, want)
		}
	}
	llvmjit := "/usr/lib/postgresql/${PG_MAJOR}/lib/llvmjit.so"
	if !strings.Contains(in, "rm -f "+llvmjit) {
		t.Errorf("the postgres install RUN does not remove %s: %q", llvmjit, in)
	}
	bitcode := "/usr/lib/postgresql/${PG_MAJOR}/lib/bitcode"
	if !recursiveRemoval(in, bitcode) {
		t.Errorf("the postgres install RUN does not remove %s with rm -r, so rm fails on the directory and the build stops: %q", bitcode, in)
	}
}

// TestPolecatImagePostgresJitFilesOnlyRemovedInInstallRun pins that no RUN other
// than the postgres install deletes the JIT files (gt-d0glu1): a removal in a
// later RUN would add a layer that still holds what it deletes.
// Mutation: move the removals into their own RUN and this goes red.
func TestPolecatImagePostgresJitFilesOnlyRemovedInInstallRun(t *testing.T) {
	t.Parallel()
	install := postgresInstallInstruction(t)
	for _, in := range dockerfileInstructions(t) {
		if !strings.HasPrefix(in, "RUN ") || in == install {
			continue
		}
		for _, frag := range []string{"libLLVM.so", "/llvmjit.so", "/bitcode"} {
			if strings.Contains(in, frag) {
				t.Errorf("RUN %q touches %s outside the postgres install RUN, which adds a layer that still holds it", in, frag)
			}
		}
	}
}
