package session

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The polecat image reads a dated Ubuntu snapshot from a base named by digest,
// so a rebuild after a security update still installs the pinned packages.
const (
	aptSourcesFile = "/etc/apt/sources.list.d/ubuntu.sources"
	aptSnapshotURI = "https://snapshot.ubuntu.com/ubuntu/${UBUNTU_SNAPSHOT}"
	aptLibICUPin   = `"libicu-dev=${LIBICU_VERSION}"`
)

var (
	digestPattern   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	snapshotPattern = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z$`)
)

// checkPolecatImageAptSnapshot returns an error naming the first requirement the
// instructions break. The sources file's fields end at the two characters
// backslash-n, the separator the Dockerfile's printf writes.
func checkPolecatImageAptSnapshot(ins []string) error {
	args, final := aptArgs(ins), ""
	for _, in := range ins {
		if rest, ok := strings.CutPrefix(in, "FROM "); ok {
			final = rest
		}
	}
	switch {
	case final != "ubuntu:24.04@${UBUNTU_BASE_DIGEST}":
		return fmt.Errorf("the final stage is FROM %q, want ubuntu:24.04@${UBUNTU_BASE_DIGEST}", final)
	case !digestPattern.MatchString(args["UBUNTU_BASE_DIGEST"]):
		return fmt.Errorf("ARG UBUNTU_BASE_DIGEST is %q, want sha256: and 64 lowercase hex digits", args["UBUNTU_BASE_DIGEST"])
	case !snapshotPattern.MatchString(args["UBUNTU_SNAPSHOT"]):
		return fmt.Errorf("ARG UBUNTU_SNAPSHOT is %q, want eight digits, T, six digits, Z", args["UBUNTU_SNAPSHOT"])
	}

	libicu := slices.IndexFunc(ins, runWith(aptLibICUPin))
	if libicu < 0 {
		return fmt.Errorf("no RUN installs %s", aptLibICUPin)
	}
	src := slices.IndexFunc(ins[:libicu], runWith(aptSourcesFile))
	if src < 0 {
		return fmt.Errorf("no RUN before the libicu-dev install writes %s, so apt reads the stock sources", aptSourcesFile)
	}
	_, rest, _ := strings.Cut(ins[src], "URIs: ")
	if uri, _, _ := strings.Cut(rest, `\n`); uri != aptSnapshotURI {
		return fmt.Errorf("the sources file names URI %q, want %s", uri, aptSnapshotURI)
	}
	_, rest, _ = strings.Cut(ins[src], "Suites: ")
	suites, _, _ := strings.Cut(rest, `\n`)
	for _, want := range []string{"noble", "noble-updates", "noble-security"} {
		if !slices.Contains(strings.Fields(suites), want) {
			return fmt.Errorf("the sources file reads suites %q, which lacks %s", suites, want)
		}
	}
	return nil
}

// aptArgs maps each ARG to its value.
func aptArgs(ins []string) map[string]string {
	args := map[string]string{}
	for _, in := range ins {
		if rest, ok := strings.CutPrefix(in, "ARG "); ok {
			if k, v, ok := strings.Cut(rest, "="); ok {
				args[k] = v
			}
		}
	}
	return args
}

// runWith matches a RUN instruction that holds substr.
func runWith(substr string) func(string) bool {
	return func(in string) bool { return strings.HasPrefix(in, "RUN ") && strings.Contains(in, substr) }
}

// TestPolecatImageAptSnapshot runs the check on the shipped Dockerfile.
func TestPolecatImageAptSnapshot(t *testing.T) {
	t.Parallel()
	if err := checkPolecatImageAptSnapshot(dockerfileInstructions(t)); err != nil {
		t.Error(err)
	}
}

// mutation breaks one requirement of a copy of the instructions.
type mutation func(t *testing.T, ins []string) []string

// subst replaces old with repl in the instruction holding old.
func subst(old, repl string) mutation {
	return func(t *testing.T, ins []string) []string {
		out := slices.Clone(ins)
		i := holding(t, out, old)
		out[i] = strings.Replace(out[i], old, repl, 1)
		return out
	}
}

// drop deletes the instruction holding substr.
func drop(substr string) mutation {
	return func(t *testing.T, ins []string) []string {
		i := holding(t, ins, substr)
		return slices.Delete(slices.Clone(ins), i, i+1)
	}
}

// moveAfter moves the instruction holding substr to just after the one holding anchor.
func moveAfter(substr, anchor string) mutation {
	return func(t *testing.T, ins []string) []string {
		out := slices.Clone(ins)
		i := holding(t, out, substr)
		line := out[i]
		out = slices.Delete(out, i, i+1)
		return slices.Insert(out, holding(t, out, anchor)+1, line)
	}
}

// holding returns the index of the first instruction holding substr. It fails t
// when none does, so a row that finds nothing to break cannot pass.
func holding(t *testing.T, ins []string, substr string) int {
	t.Helper()
	i := slices.IndexFunc(ins, func(in string) bool { return strings.Contains(in, substr) })
	if i < 0 {
		t.Fatalf("no instruction holds %q, so the row would break nothing", substr)
	}
	return i
}

// TestPolecatImageAptSnapshotRefusesBrokenRows breaks one requirement at a time on
// a copy of the shipped instructions. Each row's check must refuse, and its error
// must name the broken requirement.
//
// Mutation: delete a branch of the check and its row goes red.
func TestPolecatImageAptSnapshotRefusesBrokenRows(t *testing.T) {
	t.Parallel()
	shipped := dockerfileInstructions(t)
	args := aptArgs(shipped)
	rows := []struct {
		name   string
		mutate mutation
		want   string
	}{
		{"digest removed from FROM", subst("ubuntu:24.04@${UBUNTU_BASE_DIGEST}", "ubuntu:24.04"), "ubuntu:24.04@${UBUNTU_BASE_DIGEST}"},
		{"short digest", subst("UBUNTU_BASE_DIGEST="+args["UBUNTU_BASE_DIGEST"], "UBUNTU_BASE_DIGEST=sha256:0123"), "UBUNTU_BASE_DIGEST"},
		{"malformed date", subst("UBUNTU_SNAPSHOT="+args["UBUNTU_SNAPSHOT"], "UBUNTU_SNAPSHOT=2026-12-15"), "UBUNTU_SNAPSHOT"},
		{"sources RUN removed", drop(aptSourcesFile), aptSourcesFile},
		{"sources RUN after libicu-dev install", moveAfter(aptSourcesFile, aptLibICUPin), "before the libicu-dev install"},
		{"security suite dropped", subst("noble-updates noble-security", "noble-updates"), "noble-security"},
		{"URI on archive.ubuntu.com", subst(aptSnapshotURI, "https://archive.ubuntu.com/ubuntu/"), aptSnapshotURI},
		{"libicu-dev install removed", drop(aptLibICUPin), aptLibICUPin},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := checkPolecatImageAptSnapshot(row.mutate(t, shipped))
			switch {
			case err == nil:
				t.Fatalf("the check passes a Dockerfile with %s", row.name)
			case !strings.Contains(err.Error(), row.want):
				t.Errorf("the error %q does not name %q", err, row.want)
			}
		})
	}
}
