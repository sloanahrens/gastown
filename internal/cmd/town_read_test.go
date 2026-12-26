package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/townread"
)

// TestTownReadWritesLastLines: gt town read daemon-log prints the file's last 200 lines and nothing before them.
func TestTownReadWritesLastLines(t *testing.T) {
	t.Parallel()
	var body, want strings.Builder
	for i := 1; i <= 250; i++ {
		fmt.Fprintf(&body, "line %d\n", i)
		if i > 50 {
			fmt.Fprintf(&want, "line %d\n", i)
		}
	}
	got, err := townReadRun(t, body.String(), "daemon-log")
	if err != nil || got != want.String() {
		t.Fatalf("err = %v, stdout = %q, want the last 200 lines %q", err, got, want.String())
	}
}

func TestTownReadTailAndMatch(t *testing.T) {
	t.Parallel()
	if got, err := townReadRun(t, "x 1\nx 2\nx 3\nx 4\ny 5\ny 6\n", "daemon-log", "--tail", "2", "--match", "x"); err != nil || got != "x 3\nx 4\n" {
		t.Fatalf("err = %v, stdout = %q, want %q", err, got, "x 3\nx 4\n")
	}
}

// TestTownReadHelpNamesListed: the long help ends with Names: and one line per townread.Names() entry, with placeholders matching the args each takes.
func TestTownReadHelpNamesListed(t *testing.T) {
	t.Parallel()
	long := townReadCmd.Long
	if !strings.Contains(long, "--tail") || !strings.Contains(long, "--match") || !strings.Contains(long, "reads only the files") {
		t.Errorf("long help does not name both flags and the list it reads")
	}
	_, names, ok := strings.Cut(long, "\nNames:\n")
	if !ok {
		t.Fatalf("long help does not end with a Names: line:\n%s", long)
	}
	root := t.TempDir()
	var got []string
	for _, line := range strings.Split(strings.TrimSuffix(names, "\n"), "\n") {
		name, rest, _ := strings.Cut(line, " ")
		got = append(got, name)
		if n, want := strings.Count(rest, "<"), townReadArgCount(root, name); n != want {
			t.Errorf("help line %q has %d placeholders, want %d", line, n, want)
		}
	}
	if want := townread.Names(); !slices.Equal(got, want) {
		t.Errorf("help names = %v, want townread.Names() = %v", got, want)
	}
	for name := range townReadArgPlaceholders {
		if !slices.Contains(townread.Names(), name) {
			t.Errorf("placeholder map key %q is not one of townread.Names()", name)
		}
	}
}

// townReadArgCount returns the arg count in townread.Path's "takes N args" refusal, or 0 when it reports none.
func townReadArgCount(root, name string) int {
	var n int
	if _, err := townread.Path(root, name, nil); err != nil {
		if _, scanErr := fmt.Sscanf(err.Error(), "townread: "+name+" takes %d args", &n); scanErr != nil {
			return 0
		}
	}
	return n
}

func TestTownReadNoNameListsNames(t *testing.T) {
	t.Parallel()
	if got, err := townReadRun(t, ""); err != nil || got != strings.Join(townread.Names(), "\n")+"\n" {
		t.Fatalf("err = %v, stdout = %q, want the names", err, got)
	}
}

func TestTownReadNamesWriteError(t *testing.T) {
	t.Parallel()
	if err := runTownRead(failingWriter{}, nil, 200, "", func() (string, error) { return "", nil }); err == nil || !strings.Contains(err.Error(), "writing the names") {
		t.Fatalf("runTownRead = %v, want a write error", err)
	}
}

func TestTownReadBadFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range [][3]string{
		{"", "daemon-log --match (", "--match"},
		{"one\n", "daemon-log --tail 0", "tail 0"},
	} {
		if out, err := townReadRun(t, tc[0], strings.Fields(tc[1])...); err == nil || !strings.Contains(err.Error(), tc[2]) || out != "" {
			t.Errorf("%q: err = %v, stdout = %q; want an error naming %q and empty stdout", tc[1], err, out, tc[2])
		}
	}
}

// TestTownReadRefusals: each refusal returns an error naming what it refused, wrapping its cause where it has one, and writes nothing to stdout.
func TestTownReadRefusals(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cause := errors.New("not in a town")
	cases := []struct {
		name  string
		find  func() (string, error)
		args  []string
		cause error  // the error the refusal wraps, when it has one
		text  string // a fragment of the error text
	}{
		{"town not found", func() (string, error) { return "", cause }, []string{"daemon-log"}, cause, "finding the town"},
		{"unknown name", func() (string, error) { return root, nil }, []string{"nope"}, nil, "unknown name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			err := runTownRead(&out, tc.args, 200, "", tc.find)
			if err == nil || (tc.cause != nil && !errors.Is(err, tc.cause)) || !strings.Contains(err.Error(), tc.text) || out.Len() != 0 {
				t.Fatalf("runTownRead = %v, stdout %q; want an error with text %q wrapping %v and empty stdout", err, out.String(), tc.text, tc.cause)
			}
		})
	}
}

func townReadRun(t *testing.T, body string, args ...string) (string, error) {
	t.Helper()
	root := writeTownFiles(t, map[string]string{"daemon/daemon.log": body})
	var out bytes.Buffer
	c := newTownReadCmd(func() (string, error) { return root, nil })
	c.SetArgs(append([]string{}, args...))
	c.SetOut(&out)
	c.SetErr(&bytes.Buffer{})
	err := c.Execute()
	return out.String(), err
}
