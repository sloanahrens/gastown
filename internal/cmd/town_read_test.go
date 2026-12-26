package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTownReadWritesLastLines: gt town read daemon-log prints the file's last 200 lines and nothing before them.
func TestTownReadWritesLastLines(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "daemon"), 0o755); err != nil {
		t.Fatal(err)
	}
	var body, want strings.Builder
	for i := 1; i <= 250; i++ {
		fmt.Fprintf(&body, "line %d\n", i)
		if i > 50 {
			fmt.Fprintf(&want, "line %d\n", i)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "daemon", "daemon.log"), []byte(body.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runTownRead(&out, []string{"daemon-log"}, func() (string, error) { return root, nil }); err != nil {
		t.Fatalf("runTownRead = %v, want nil", err)
	}
	if out.String() != want.String() {
		t.Fatalf("stdout = %q, want the last 200 lines %q", out.String(), want.String())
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
			err := runTownRead(&out, tc.args, tc.find)
			if err == nil || (tc.cause != nil && !errors.Is(err, tc.cause)) || !strings.Contains(err.Error(), tc.text) || out.Len() != 0 {
				t.Fatalf("runTownRead = %v, stdout %q; want an error with text %q wrapping %v and empty stdout", err, out.String(), tc.text, tc.cause)
			}
		})
	}
}
