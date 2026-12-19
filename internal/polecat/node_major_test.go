package polecat

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

var (
	nodeMajorPlaces = [...]string{"deploy/ci-base/Dockerfile", "deploy/polecat/Dockerfile", "docs/forgejo-runbook.md"}
	nodeMajorRE     = regexp.MustCompile(`(?m)^[ \t]*ARG[ \t]+(?:CI_NODE_MAJOR|NODE_VERSION)=(\d+)\b`)
	runbookNodeRE   = regexp.MustCompile(`(?s)runner image.{0,200}?Node[ \t]+(\d+)\b`)
)

// nodeMajorProblems returns one message per place whose Node major is
// missing, below 22, or differs from the other places (gt-86lg1p).
func nodeMajorProblems(ciBase, polecat, runbook string) []string {
	var majors [3]int
	for i, re := range [3]*regexp.Regexp{nodeMajorRE, nodeMajorRE, runbookNodeRE} {
		if m := re.FindStringSubmatch([3]string{ciBase, polecat, runbook}[i]); m != nil {
			majors[i], _ = strconv.Atoi(m[1])
		}
	}
	var problems []string
	for i, m := range majors {
		switch {
		case m == 0:
			problems = append(problems, nodeMajorPlaces[i]+": no Node major found")
		case m < 22:
			problems = append(problems, nodeMajorPlaces[i]+": Node major "+strconv.Itoa(m)+" is below 22")
		case m != majors[(i+1)%3] && m != majors[(i+2)%3]:
			problems = append(problems, nodeMajorPlaces[i]+": Node major "+strconv.Itoa(m)+" differs from the other places")
		}
	}
	return problems
}

// TestNodeMajorAgreesAcrossPlaces keeps the three Node naming places on one major, at least 22 (gt-86lg1p).
func TestNodeMajorAgreesAcrossPlaces(t *testing.T) {
	t.Parallel()
	var texts [3]string
	for i, rel := range nodeMajorPlaces {
		b, err := os.ReadFile(filepath.Join(modroot.Root(t), rel))
		if err != nil {
			t.Fatal(err)
		}
		texts[i] = string(b)
	}
	nodeCheck := `RUN node --version && test "$(node --version | cut -d. -f1)" = "v${CI_NODE_MAJOR}"`
	if got := nodeMajorProblems(texts[0], texts[1], texts[2]); len(got) != 0 || !strings.Contains(texts[0], nodeCheck) {
		t.Fatalf("nodeMajorProblems = %v; Node major check present = %v", got, strings.Contains(texts[0], nodeCheck))
	}
	for _, tc := range []struct {
		i        int
		old, new string
	}{
		{0, "ARG CI_NODE_MAJOR=22", "ARG CI_NODE_MAJOR=20"},
		{0, "ARG CI_NODE_MAJOR=22", "ARG CI_NODE_MAJOR="},
		{1, "ARG NODE_VERSION=22.", "ARG NODE_VERSION=20."},
		{2, "Node 22", "Node 20"},
		{2, "Node 22", "Node 24"},
	} {
		out := texts
		out[tc.i] = strings.Replace(out[tc.i], tc.old, tc.new, 1)
		if got := nodeMajorProblems(out[0], out[1], out[2]); len(got) != 1 || !strings.Contains(got[0], nodeMajorPlaces[tc.i]) {
			t.Errorf("%s %q: nodeMajorProblems = %v, want one message naming %s", nodeMajorPlaces[tc.i], tc.new, got, nodeMajorPlaces[tc.i])
		}
	}
}
