package session

import (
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
