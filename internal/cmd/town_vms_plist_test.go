package cmd

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTownVMsPlistGolden pins the com.gastown.colima-vms job to the golden: a
// thin wrapper that runs gt town vms start at load, with the Mac's PATH and
// HOME, RunAtLoad true and KeepAlive false.
func TestTownVMsPlistGolden(t *testing.T) {
	t.Parallel()
	got, err := renderTownVMsPlist("/Users/x/.local/bin/gt", "/Users/x")
	if err != nil {
		t.Fatalf("rendering the com.gastown.colima-vms plist: %v", err)
	}
	if err := compareGolden("testdata/town_vms_plist.golden", string(got)); err != nil {
		t.Error(err)
	}
}

// TestTownVMsPlistProcessTypeStandard: the job runs at Standard priority, so the
// VM network processes it starts, which inherit it, are not starved under load
// (gt-bmbgpe).
func TestTownVMsPlistProcessTypeStandard(t *testing.T) {
	t.Parallel()
	got, err := renderTownVMsPlist("/Users/x/.local/bin/gt", "/Users/x")
	if err != nil {
		t.Fatal(err)
	}
	const want = "<key>ProcessType</key>\n\t<string>Standard</string>"
	if !strings.Contains(string(got), want) {
		t.Errorf("the plist does not run at Standard priority:\n%s", got)
	}
}

// TestTownVMsPlistEscapesValues checks that both the gt binary path and the
// home path, each holding an XML special character, reach the plist escaped, so
// neither can end a string node early.
func TestTownVMsPlistEscapesValues(t *testing.T) {
	t.Parallel()
	got, err := renderTownVMsPlist("/Users/a&b/.local/bin/gt", "/Users/a&b")
	if err != nil {
		t.Fatalf("rendering the plist: %v", err)
	}
	doc := string(got)
	if strings.Contains(doc, "a&b") {
		t.Errorf("the plist holds an unescaped value:\n%s", doc)
	}
	const wantGT = "<string>/Users/a&amp;b/.local/bin/gt</string>"
	if !strings.Contains(doc, wantGT) {
		t.Errorf("the plist lacks %s:\n%s", wantGT, doc)
	}
	const wantLog = "<string>/Users/a&amp;b/gt/daemon/colima-vms.log</string>"
	if !strings.Contains(doc, wantLog) {
		t.Errorf("the plist lacks %s:\n%s", wantLog, doc)
	}
}

// TestTownVMsPlistWriteFailure checks that a failed write is an error, so a
// partial plist is never handed out as a rendered one.
func TestTownVMsPlistWriteFailure(t *testing.T) {
	t.Parallel()
	err := writeTownVMsPlist(forwardPlistFailingWriter{}, "/Users/x/.local/bin/gt", "/Users/x")
	if err == nil {
		t.Fatal("a failed write of the plist was reported as success")
	}
}

// TestTownVMsPlistRenderFailureReturnsNoBytes: a render that fails after writing a
// prefix returns no bytes with its error, so a partial job never travels with it.
func TestTownVMsPlistRenderFailureReturnsNoBytes(t *testing.T) {
	t.Parallel()
	partialThenFail := func(w io.Writer, _, _ string) error {
		if _, err := w.Write([]byte("<?xml version=\"1.0\"?>")); err != nil {
			return err
		}
		return errors.New("disk full")
	}
	got, err := renderTownVMsPlistWith(partialThenFail, "/Users/x/.local/bin/gt", "/Users/x")
	if err == nil {
		t.Fatal("a failed render was reported as success")
	}
	if len(got) != 0 {
		t.Errorf("a failed render returned %q with its error, want no bytes", got)
	}
}

// TestTownVMsPlistCommandPrints: `gt town vms plist --gt <gt> --home <home>` prints
// exactly what renderTownVMsPlist renders for those arguments, and only prints: it
// takes no positional argument and is registered under `gt town vms` (gt-097npg).
func TestTownVMsPlistCommandPrints(t *testing.T) {
	t.Parallel()
	const gt, home = "/Users/x/.local/bin/gt", "/Users/x"
	want, err := renderTownVMsPlist(gt, home)
	if err != nil {
		t.Fatal(err)
	}
	cmd := newTownVMsPlistCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--gt", gt, "--home", home})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("plist: %v", err)
	}
	if out.String() != string(want) {
		t.Errorf("stdout = %q, want renderTownVMsPlist's %q", out.String(), want)
	}
	registered := false
	for _, c := range townVmsCmd.Commands() {
		registered = registered || c.Name() == "plist"
	}
	if !registered {
		t.Error("`plist` is not registered under `gt town vms`")
	}
}

// TestTownVMsPlistCommandRefusals: both flags are required and no positional
// argument is taken, each refused with nothing printed; a stdout that fails to take
// the plist is the command's error (gt-097npg).
func TestTownVMsPlistCommandRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no --gt", []string{"--home", "/Users/x"}, "gt"},
		{"no --home", []string{"--gt", "/Users/x/.local/bin/gt"}, "home"},
		{"a positional argument", []string{"--gt", "/Users/x/.local/bin/gt", "--home", "/Users/x", "extra"}, "unknown command"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := newTownVMsPlistCmd()
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&bytes.Buffer{})
			cmd.SetArgs(tc.args)
			err := cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to name %q", err, tc.want)
			}
			if out.Len() != 0 {
				t.Errorf("stdout = %q, want nothing printed on a refusal", out.String())
			}
		})
	}
	t.Run("a stdout that fails", func(t *testing.T) {
		t.Parallel()
		cmd := newTownVMsPlistCmd()
		cmd.SetOut(failingWriter{})
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{"--gt", "/Users/x/.local/bin/gt", "--home", "/Users/x"})
		if err := cmd.Execute(); err == nil {
			t.Error("a failed write of the plist to stdout was reported as success")
		}
	})
}

// TestTownVMsPlistCommandOutWritesFile: with --out the command writes exactly the
// bytes the print form gives to that file with mode 0644, replacing an existing file
// of another mode, and prints nothing to stdout (gt-9tan46).
func TestTownVMsPlistCommandOutWritesFile(t *testing.T) {
	t.Parallel()
	const gt, home = "/Users/x/.local/bin/gt", "/Users/x"
	want, err := renderTownVMsPlist(gt, home)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "colima-vms.plist")
	if err := os.WriteFile(path, []byte("an older job"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := newTownVMsPlistCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--gt", gt, "--home", home, "--out", path})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("plist --out: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(want) {
		t.Errorf("file = %q (%v), want the rendered plist", got, err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("mode = %v (%v), want 0644", info, err)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want nothing printed with --out", out.String())
	}
}

// TestTownVMsPlistCommandOutErrorNamesPath: an --out under a missing directory is an
// error naming the path, and leaves no file (gt-9tan46).
func TestTownVMsPlistCommandOutErrorNamesPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "missing", "colima-vms.plist")
	cmd := newTownVMsPlistCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"--gt", "/Users/x/.local/bin/gt", "--home", "/Users/x", "--out", path})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("err = %v, want it to name %q", err, path)
	}
	if _, statErr := os.Stat(filepath.Dir(path)); !os.IsNotExist(statErr) {
		t.Errorf("the missing directory exists (%v): the command made it or a file", statErr)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("the target directory holds %d entries after a failed write, want none", len(entries))
	}
}

// TestTownVMsPlistRefuses: arguments that would render a broken launchd job are
// refused with an error naming the flag and nothing printed or written: a relative
// or empty --gt, a relative or empty --home, and a newline or carriage return in
// either (gt-i6d00y).
func TestTownVMsPlistRefuses(t *testing.T) {
	t.Parallel()
	const goodGT, goodHome = "/Users/x/.local/bin/gt", "/Users/x"
	for _, tc := range []struct {
		name     string
		gt, home string
		want     string // the flag the error names
	}{
		{"a relative --gt", "bin/gt", goodHome, "--gt"},
		{"an empty --gt", "", goodHome, "--gt"},
		{"a newline in --gt", "/Users/x/.local/bin/gt\n", goodHome, "--gt"},
		{"a carriage return in --gt", "/Users/x/.local/bin\r/gt", goodHome, "--gt"},
		{"a relative --home", goodGT, "Users/x", "--home"},
		{"an empty --home", goodGT, "", "--home"},
		{"a newline in --home", goodGT, "/Users/x\n/evil", "--home"},
		{"a carriage return in --home", goodGT, "/Users/x\r", "--home"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "colima-vms.plist")
			for _, withOut := range []bool{false, true} {
				cmd := newTownVMsPlistCmd()
				var stdout bytes.Buffer
				cmd.SetOut(&stdout)
				cmd.SetErr(&bytes.Buffer{})
				args := []string{"--gt", tc.gt, "--home", tc.home}
				if withOut {
					args = append(args, "--out", out)
				}
				cmd.SetArgs(args)
				err := cmd.Execute()
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("--out %t: err = %v, want a refusal naming %s", withOut, err, tc.want)
				}
				if stdout.Len() != 0 {
					t.Errorf("--out %t: stdout = %q, want nothing printed on a refusal", withOut, stdout.String())
				}
				if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
					t.Errorf("--out %t: a file was written on a refusal (%v)", withOut, statErr)
				}
			}
		})
	}
}

// TestTownVMsPlistKeys: the rendered job is XML and carries RunAtLoad true and
// KeepAlive false, the two keys that decide when launchd starts it and whether it
// restarts it, so a failed start is read in its log rather than retried in a loop
// (gt-i6d00y).
func TestTownVMsPlistKeys(t *testing.T) {
	t.Parallel()
	got, err := renderTownVMsPlist("/Users/x/.local/bin/gt", "/Users/x")
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	dec := xml.NewDecoder(bytes.NewReader(got))
	var lastKey string
	for {
		tok, err := dec.Token()
		if err != nil {
			if err.Error() != "EOF" {
				t.Fatalf("the rendered plist is not XML: %v", err)
			}
			break
		}
		el, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if el.Name.Local == "key" {
			var k string
			if err := dec.DecodeElement(&k, &el); err != nil {
				t.Fatal(err)
			}
			lastKey = k
			continue
		}
		if lastKey != "" && (el.Name.Local == "true" || el.Name.Local == "false") {
			values[lastKey] = el.Name.Local
			lastKey = ""
		}
	}
	if values["RunAtLoad"] != "true" || values["KeepAlive"] != "false" {
		t.Errorf("RunAtLoad = %q, KeepAlive = %q; want true and false", values["RunAtLoad"], values["KeepAlive"])
	}
}
