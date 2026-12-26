package cmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/taskmap"
	"github.com/steveyegge/gastown/internal/townread"
)

// TestTownListListing: the command passes --tail and --match through to the listing and prints no file contents.
func TestTownListListing(t *testing.T) {
	t.Parallel()
	root := writeTownFiles(t, map[string]string{
		".runtime/gate-logs/gastown/a.log": "SECRET-A",
		".runtime/gate-logs/gastown/b.log": "SECRET-B",
	})
	// Fixed times make a.log newer whatever order writeTownFiles wrote the map in.
	base := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	for rel, tm := range map[string]time.Time{
		".runtime/gate-logs/gastown/b.log": base,
		".runtime/gate-logs/gastown/a.log": base.Add(time.Hour),
	} {
		if err := os.Chtimes(filepath.Join(root, rel), tm, tm); err != nil {
			t.Fatalf("chtimes %s: %v", rel, err)
		}
	}
	find := func() (string, error) { return root, nil }
	for _, tc := range []struct{ args, want string }{
		{"gate-logs gastown --tail 1", "\ta.log\n"},
		{`gate-logs gastown --match b\.log$`, "\tb.log\n"},
	} {
		out, err := townListRun(find, strings.Fields(tc.args)...)
		if err != nil || strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, tc.want) || strings.Contains(out, "SECRET") {
			t.Fatalf("%s: err = %v, stdout = %q; want one line ending %q without contents", tc.args, err, out, tc.want)
		}
	}
}

func TestTownListNoNameAndHelp(t *testing.T) {
	t.Parallel()
	out, err := townListRun(func() (string, error) { return "", errors.New("find ran without a name") })
	if want := strings.Join(townread.ListNames(), "\n") + "\n"; err != nil || out != want {
		t.Fatalf("err = %v, stdout = %q; want the names %q", err, out, want)
	}
	long := newTownListCmd(nil).Long
	if !strings.Contains(long, "names, sizes and times, never contents") {
		t.Errorf("long help does not say it prints names, sizes and times, never contents:\n%s", long)
	}
	_, names, ok := strings.Cut(long, "\nNames:\n")
	if !ok {
		t.Fatalf("long help does not name the list:\n%s", long)
	}
	wantArgs := map[string]string{"gate-logs": "<rig>", "verdicts": "<rig> [bead]", "polecat-prompts": ""}
	lines := strings.Split(strings.TrimSpace(names), "\n")
	if len(lines) != len(townread.ListNames()) {
		t.Fatalf("help has %d entries, want %d", len(lines), len(townread.ListNames()))
	}
	for i, line := range lines {
		name, rest, _ := strings.Cut(line, " ")
		if name != townread.ListNames()[i] || strings.TrimSpace(rest) != wantArgs[name] {
			t.Errorf("help line %d = %q, want %q with args %q", i, line, townread.ListNames()[i], wantArgs[name])
		}
	}
}

// TestTownListRefusals: each refusal writes nothing to stdout.
func TestTownListRefusals(t *testing.T) {
	t.Parallel()
	cause := errors.New("not in a town")
	root := t.TempDir()
	found := func() (string, error) { return root, nil }
	for _, tc := range []struct {
		label string
		args  []string
		find  func() (string, error)
		text  string
	}{
		{"bad match", []string{"polecat-prompts", "--match", "("}, found, "--match"},
		{"town find", []string{"polecat-prompts"}, func() (string, error) { return "", cause }, "finding the town"},
		{"list refusal", []string{"polecat-prompts"}, found, "missing folder"},
		{"wrong arg count", []string{"gate-logs"}, found, "takes 1 arg, got 0"},
		{"bad arg", []string{"gate-logs", ".."}, found, `arg ".." starts with '.'`},
	} {
		t.Run(tc.label, func(t *testing.T) {
			t.Parallel()
			out, err := townListRun(tc.find, tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.text) || out != "" {
				t.Fatalf("err = %v, stdout = %q; want an error naming %q and empty stdout", err, out, tc.text)
			}
		})
	}
	if err := runTownList(failingWriter{}, nil, 200, "", found); err == nil || !strings.Contains(err.Error(), "writing the names") {
		t.Fatalf("write error = %v; want writing the names", err)
	}
}

func TestTownListTaskmapEntry(t *testing.T) {
	t.Parallel()
	if e, ok := taskmap.Lookup("town list"); !ok || e.Group != "host" {
		t.Fatalf("taskmap.Lookup(\"town list\") = %+v, %v; want a host entry", e, ok)
	}
}

func townListRun(find func() (string, error), args ...string) (string, error) {
	c := newTownListCmd(find)
	var out, errOut bytes.Buffer
	c.SetArgs(append([]string{}, args...))
	c.SetOut(&out)
	c.SetErr(&errOut)
	err := c.Execute()
	return out.String(), err
}
