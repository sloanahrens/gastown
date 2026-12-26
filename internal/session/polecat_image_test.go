package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// polecatImageStandardDirProblems returns one message for each instruction in
// dockerfile that puts anything other than the test engineering standard into
// /etc/gt, and for a Dockerfile without the standard's COPY. It first joins
// backslash continuations and skips comment lines, then requires every
// instruction naming /etc/gt to be exactly the standard's COPY or the chmod
// that makes the directory searchable, and refuses a COPY or ADD whose
// destination is /, /etc or /etc/. A path reached by a relative name is not
// seen, whether by a RUN or by a COPY or ADD destination resolved against
// WORKDIR, and a standard COPY in a stage the final image does not use still
// counts as present.
func polecatImageStandardDirProblems(dockerfile string) []string {
	const (
		standardCopy  = "COPY --chmod=0644 test-engineering.md /etc/gt/test-engineering.md"
		standardChmod = "RUN chmod 0755 /etc/gt"
	)
	var problems []string
	haveStandardCopy := false
	joined := strings.ReplaceAll(dockerfile, "\\\n", " ")
	for _, line := range strings.Split(joined, "\n") {
		in := strings.TrimSpace(line)
		if in == "" || strings.HasPrefix(in, "#") {
			continue
		}
		if in == standardCopy {
			haveStandardCopy = true
		}
		if strings.Contains(in, "/etc/gt") && in != standardCopy && in != standardChmod {
			problems = append(problems, fmt.Sprintf("instruction touches /etc/gt: %q", in))
			continue
		}
		fields := strings.Fields(in)
		if len(fields) == 0 {
			continue
		}
		if !strings.EqualFold(fields[0], "COPY") && !strings.EqualFold(fields[0], "ADD") {
			continue
		}
		dest := strings.Trim(fields[len(fields)-1], `"[],`)
		if dest == "/" || dest == "/etc" || dest == "/etc/" {
			problems = append(problems, fmt.Sprintf("%q copies into %s, which can place a file under /etc/gt", in, dest))
		}
	}
	if !haveStandardCopy {
		problems = append(problems, "no COPY of test-engineering.md to /etc/gt/test-engineering.md")
	}
	return problems
}

// TestPolecatImageStandardDir pins that the polecat image puts nothing into
// /etc/gt except the test engineering standard: sandbox seats are about to
// read that directory, and the operator approved the read on condition of this
// guard (hq-5id2q, gt-d45g4p).
func TestPolecatImageStandardDir(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join(modroot.Root(t), "deploy", "polecat", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	const standard = "COPY --chmod=0644 test-engineering.md /etc/gt/test-engineering.md\nRUN chmod 0755 /etc/gt\n"
	tests := []struct {
		name        string
		dockerfile  string
		wantProblem bool
	}{
		{"committed", string(data), false},
		{"second file copied into /etc/gt/", standard + "COPY other.md /etc/gt/other.md\n", true},
		{"ADD into /etc/gt", standard + "ADD other.md /etc/gt/other.md\n", true},
		{"RUN writes a file under /etc/gt", standard + "RUN echo x > /etc/gt/other.md\n", true},
		{"directory copied to /etc/", standard + "COPY deploy/ /etc/\n", true},
		{"text without the standard COPY", "RUN chmod 0755 /etc/gt\n", true},
		// Blind spots the guard documents: a relative name and an unused stage.
		{"COPY by a relative name is not seen", standard + "COPY other.md etc/gt/other.md\n", false},
		{"standard COPY only in an unused stage", "FROM scratch AS unused\n" + standard + "FROM scratch\n", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			problems := polecatImageStandardDirProblems(tt.dockerfile)
			if got := len(problems) > 0; got != tt.wantProblem {
				t.Errorf("polecatImageStandardDirProblems() = %q, want problem=%v", problems, tt.wantProblem)
			}
		})
	}
}
