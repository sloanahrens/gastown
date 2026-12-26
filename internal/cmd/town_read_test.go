package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	got, err := townReadRun(t, "x 1\nx 2\nx 3\nx 4\ny 5\ny 6\n", "daemon-log", "--tail", "2", "--match", "x")
	if err != nil || got != "x 3\nx 4\n" {
		t.Fatalf("err = %v, stdout = %q, want %q", err, got, "x 3\nx 4\n")
	}
}

func TestTownReadHelpNamesListed(t *testing.T) {
	t.Parallel()
	for _, want := range append([]string{"--tail", "--match", "reads only the files"}, townread.Names()...) {
		if !strings.Contains(townReadCmd.Long, want) {
			t.Errorf("long help does not say %q", want)
		}
	}
}

func TestTownReadNoNameListsNames(t *testing.T) {
	t.Parallel()
	got, err := townReadRun(t, "")
	if want := strings.Join(townread.Names(), "\n") + "\n"; err != nil || got != want {
		t.Fatalf("err = %v, stdout = %q, want %q", err, got, want)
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
		out, err := townReadRun(t, tc[0], strings.Fields(tc[1])...)
		if err == nil || !strings.Contains(err.Error(), tc[2]) || out != "" {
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
	root := t.TempDir()
	if body != "" {
		if err := os.MkdirAll(filepath.Join(root, "daemon"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(root, "daemon", "daemon.log"), body)
	}
	var out bytes.Buffer
	c := newTownReadCmd(func() (string, error) { return root, nil })
	c.SetArgs(args)
	c.SetOut(&out)
	err := c.Execute()
	return out.String(), err
}
