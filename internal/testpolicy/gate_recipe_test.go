package testpolicy

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// gateQuotaCommand is the command the gate unit tier's width comes from (gt-g9fnsa).
const gateQuotaCommand = "go run ./internal/testpolicy/cmd/cpuquota"

var (
	gateQuotaAssignment = regexp.MustCompile(`(\w+)=\$\$?\(` + regexp.QuoteMeta(gateQuotaCommand) + `\)`)
	gateLiteralWidth    = regexp.MustCompile(`-p[= ]+[0-9]+|GOMAXPROCS=[0-9]+`)
	// gateQuotaRefusal matches the case arm that refuses an empty or
	// non-numeric quota. The empty alternative ('') and the glob *[!0-9]* are
	// only visible in the raw recipe, and the glob does not match the empty
	// string, so both are needed (gt-i84ty4).
	gateQuotaRefusal = regexp.MustCompile(`case\s+\$\$?(\w+)\s+in\s+''\|\*\[!0-9\]\*\)([^\n]*?)(?:;;|esac)`)
	// gateQuotaExit matches exit 1 as the arm's last command, so an earlier
	// echo "exit 1" does not stand in for it.
	gateQuotaExit = regexp.MustCompile(`(?:^|;)\s*exit\s+1\s*$`)
)

// gateQuotaProblem returns why makefile's gate-test recipe does not read the CPU quota once, take both GOMAXPROCS and -p from it, and refuse an empty or non-numeric quota before the unit tier, or "".
func gateQuotaProblem(makefile string) string {
	m := gateRecipe.FindStringSubmatch(makefile)
	if m == nil {
		return "the Makefile has no gate-test recipe"
	}
	shell := gateQuoted.ReplaceAllString(gateContinued.ReplaceAllString(gateComment.ReplaceAllString(m[1], ""), ""), "")
	found := gateQuotaAssignment.FindAllStringSubmatchIndex(shell, -1)
	if len(found) != 1 {
		return "the recipe does not read the CPU quota into a variable exactly once"
	}
	q := shell[found[0][2]:found[0][3]]
	if w := gateLiteralWidth.FindString(shell); w != "" {
		return "the recipe carries a literal width (" + w + ")"
	}
	// Anchor the name at a word boundary, as the unit check below does: an
	// assignment to a longer name that ends in q (xq=4) is not a second
	// assignment of q (gt-h3ps91).
	assign := regexp.MustCompile(`\b` + regexp.QuoteMeta(q) + `=`)
	if len(assign.FindAllStringIndex(shell, -1)) != 1 {
		return "the recipe assigns the quota variable more than once"
	}
	// GOMAXPROCS and go test -p must sit in one simple command: no shell
	// separator (; && || |) between them, or the assignment skips the test
	// binary (gt-hgpofn).
	d, cmd := `\$\$?`, regexp.QuoteMeta(gateQuotaCommand)
	unit := regexp.MustCompile(`\b` + q + `=` + d + `\(` + cmd + `\)[^\n]*GOMAXPROCS=` + d + q + `[^;&|\n]*go test -p ` + d + q)
	if !unit.MatchString(shell) {
		return "the gate-test recipe does not take both GOMAXPROCS and -p from one cpuquota read"
	}
	// The raw recipe keeps quotes so the empty alternative ('') stays visible.
	// The arm's exit must be its last command and sit before the unit tier: an
	// exit 1 after its ;; or esac runs as another command and cannot stop the
	// unit tier (gt-i84ty4).
	raw := gateContinued.ReplaceAllString(gateComment.ReplaceAllString(m[1], ""), "")
	loc := gateQuotaRefusal.FindStringSubmatchIndex(raw)
	if loc == nil || raw[loc[2]:loc[3]] != q || !gateQuotaExit.MatchString(strings.TrimSpace(raw[loc[4]:loc[5]])) || strings.Index(raw, "go test -p") < loc[0] {
		return "the gate-test recipe does not refuse an empty or non-numeric quota before the unit tier"
	}
	return ""
}

// readMakefile returns the repo's Makefile for the gate recipe tests, failing t
// if it cannot be read.
func readMakefile(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(modroot.Root(t), "Makefile"))
	if err != nil {
		t.Fatalf("read the Makefile: %v", err)
	}
	return data
}

// TestGateRecipe pins one cpuquota read whose output is the unit tier's -p
// width and GOMAXPROCS, and an empty or non-numeric quota refused before the
// unit tier (gt-4fkvjg, gt-i84ty4).
func TestGateRecipe(t *testing.T) {
	t.Parallel()
	data := readMakefile(t)
	if p := gateQuotaProblem(string(data)); p != "" {
		t.Fatalf("gate-test: %s\n%s", p, data)
	}
}

// TestGateRecipeRejects fails each refusal gateQuotaProblem makes, asserting
// each case's own reason, and pins that the shipped recipe's own refusal is
// what the check depends on.
func TestGateRecipeRejects(t *testing.T) {
	t.Parallel()
	data := readMakefile(t)
	const quota = "q=$$(go run ./internal/testpolicy/cmd/cpuquota)"
	const noRead = "the recipe does not read the CPU quota into a variable exactly once"
	const notBoth = "the gate-test recipe does not take both GOMAXPROCS and -p from one cpuquota read"
	const noNumeric = "the gate-test recipe does not refuse an empty or non-numeric quota before the unit tier"
	const wired = quota + "; GOMAXPROCS=$$q go test -p $$q ./..."
	for _, tc := range []struct{ name, makefile, want string }{
		{"literal -p 16", "gate-test:\n\t@" + quota + "; GOMAXPROCS=$$q go test -p 16 ./...\n", "the recipe carries a literal width (-p 16)"},
		{"no quota read", "gate-test:\n\t@GOMAXPROCS=$$q go test -p $$q ./...\n", noRead},
		{"q reassigned", "gate-test:\n\t@" + quota + "; q=4; GOMAXPROCS=$$q go test -p $$q ./...\n", "the recipe assigns the quota variable more than once"},
		{"GOMAXPROCS not from q", "gate-test:\n\t@" + quota + "; GOMAXPROCS=$$n go test -p $$q ./...\n", notBoth},
		{"quota after the go test", "gate-test:\n\t@GOMAXPROCS=$$q go test -p $$q ./...; " + quota + "\n", notBoth},
		{"GOMAXPROCS on another command", "gate-test:\n\t@" + quota + "; GOMAXPROCS=$$q go vet ./...; go test -p $$q ./...\n", notBoth},
		{"no recipe", "all:\n\t@true\n", "the Makefile has no gate-test recipe"},
		{"no numeric check", "gate-test:\n\t@" + wired + "\n", noNumeric},
		{"empty-only check", "gate-test:\n\t@" + quota + "; case $$q in '') exit 1;; esac; GOMAXPROCS=$$q go test -p $$q ./...\n", noNumeric},
		{"numeric check after the unit tier", "gate-test:\n\t@" + wired + "; case $$q in ''|*[!0-9]*) exit 1;; esac\n", noNumeric},
		{"empty arm with a later exit 1", "gate-test:\n\t@" + quota + "; case $$q in ''|*[!0-9]*) ;; esac; GOMAXPROCS=$$q go test -p $$q ./... || exit 1\n", noNumeric},
		{"arm echoes exit 1", "gate-test:\n\t@" + quota + "; case $$q in ''|*[!0-9]*) echo \"exit 1\";; esac; GOMAXPROCS=$$q go test -p $$q ./...\n", noNumeric},
	} {
		if got := gateQuotaProblem(tc.makefile); got != tc.want {
			t.Errorf("%s: gateQuotaProblem = %q, want %q", tc.name, got, tc.want)
		}
	}
	// The shipped recipe's refusal is load-bearing: drop its arm from the real
	// gate-test recipe and gateQuotaProblem must refuse the result. On a tree
	// without that arm there is nothing to drop, so this fails there too
	// (gt-i84ty4).
	m := gateRecipe.FindStringSubmatch(string(data))
	if m == nil {
		t.Fatalf("the Makefile has no gate-test recipe")
	}
	without := gateQuotaRefusal.ReplaceAllString(m[1], "")
	if without == m[1] {
		t.Fatalf("the shipped gate-test recipe carries no empty or non-numeric quota refusal")
	}
	if got := gateQuotaProblem("gate-test:\n" + without); got != noNumeric {
		t.Errorf("shipped recipe without the quota refusal: gateQuotaProblem = %q, want %q", got, noNumeric)
	}
}

// TestGateRecipeQuotaNameCount pins that the quota assignment count is
// anchored at a word boundary: an assignment to a longer name that ends in the
// quota name (xq=4) is not a second assignment of the quota variable
// (gt-h3ps91).
func TestGateRecipeQuotaNameCount(t *testing.T) {
	t.Parallel()
	const quota = "q=$$(go run ./internal/testpolicy/cmd/cpuquota)"
	makefile := "gate-test:\n\t@" +
		"case $$q in ''|*[!0-9]*) exit 1;; esac; " +
		quota + "; xq=4; GOMAXPROCS=$$q go test -p $$q ./...\n"
	if p := gateQuotaProblem(makefile); p != "" {
		t.Errorf("xq=4 is not a reassignment of q: gateQuotaProblem = %q, want %q", p, "")
	}
}
