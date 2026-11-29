package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/unittier"
)

func TestMain(m *testing.M) { os.Exit(unittier.Main(m)) }

// TestSquashRehearseMain: an unknown flag exits 2 and stderr names it, with
// nothing on stdout (gt-he4k5s).
func TestSquashRehearseMain(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	args := []string{
		"--addr", "127.0.0.1:1", "--database", "gt", "--token", "rehearsal",
		"--record", filepath.Join(t.TempDir(), "record.jsonl"), "--nope",
	}
	if code := run(args, &stdout, &stderr); code != 2 {
		t.Fatalf("run = %d, want 2 (stderr %q)", code, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing on a refusal", stdout.String())
	}
	if !strings.Contains(stderr.String(), "nope") {
		t.Errorf("stderr = %q, want it to name the unknown flag", stderr.String())
	}
}
