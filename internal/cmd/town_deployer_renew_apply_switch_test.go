package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
)

// deployerSelfFiles is the file layer under the switcher: it copies for real
// inside the test directory, fails the one path a row names, and records every
// path it opens so a row can show that no key file was read.
type deployerSelfFiles struct {
	failCopy, failRename string
	opened               []string
}

func (f *deployerSelfFiles) copyFile(src, dst string, mode os.FileMode) error {
	f.opened = append(f.opened, src)
	if src == f.failCopy {
		return errors.New("copy refused")
	}
	return copyDeployerFile(src, dst, mode)
}

func (f *deployerSelfFiles) rename(from, to string) error {
	f.opened = append(f.opened, from)
	if to == f.failRename {
		return errors.New("rename refused")
	}
	return os.Rename(from, to)
}

func writeDeployerSelfFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatalf("write %s: %v", filepath.Base(path), err)
	}
}

func readDeployerSelfFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Base(path), err)
	}
	return string(data)
}

const deployerSelfStamp = "20261220T120000Z"

func TestDeployerSelfSwitcher(t *testing.T) {
	t.Parallel()
	const oldKubeText, newKubeText, newCertText = "old kubeconfig\n", "new kubeconfig\n", "new certificate\n"
	fixed := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	rows := []struct {
		name                 string
		id                   deployercred.Identity
		noCert               bool
		failCopy, failRename string // "kube", "newCert" or "newKube": the path that fails
		wantErr              string
		wantWayBack          bool
		backedUp, published  bool // the backup and the shared certificate exist
		moved                bool // the live kubeconfig is the new one
	}{
		{name: "a good switch publishes the certificate, then replaces the kubeconfig", id: deployercred.IdentityApply, backedUp: true, published: true, moved: true},
		{name: "an identity other than apply is refused and writes nothing", id: deployercred.IdentityOps, wantErr: "gt-deployer-ops is not renewed by the deployer account"},
		{name: "a missing new certificate is refused before any write", id: deployercred.IdentityApply, noCert: true, wantErr: "the new certificate"},
		{name: "a backup copy error returns before any other write", id: deployercred.IdentityApply, failCopy: "kube", wantErr: "back up the kubeconfig"},
		{name: "a certificate write error keeps the old kubeconfig and names the backup", id: deployercred.IdentityApply, failCopy: "newCert", wantErr: "publish the certificate", wantWayBack: true, backedUp: true},
		{name: "a kubeconfig copy error after the certificate names the backup", id: deployercred.IdentityApply, failCopy: "newKube", wantErr: "switch the kubeconfig", wantWayBack: true, backedUp: true, published: true},
		{name: "a kubeconfig rename error names the backup", id: deployercred.IdentityApply, failRename: "kube", wantErr: "switch the kubeconfig", wantWayBack: true, backedUp: true, published: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			kube := filepath.Join(dir, "live", "gt-deployer-apply.kubeconfig")
			backup := kube + ".before-" + deployerSelfStamp
			shared := filepath.Join(dir, "shared", "certs", "gt-deployer-apply.crt")
			newDir := filepath.Join(dir, "new")
			mustMkdirAll(t, filepath.Dir(kube))
			mustMkdirAll(t, filepath.Dir(shared))
			mustMkdirAll(t, newDir)
			writeDeployerSelfFile(t, kube, oldKubeText)
			writeDeployerSelfFile(t, filepath.Join(newDir, "gt-deployer-apply.key"), "private key\n")
			writeDeployerSelfFile(t, filepath.Join(newDir, "gt-deployer-apply.kubeconfig"), newKubeText)
			newCert := filepath.Join(newDir, "gt-deployer-apply.crt")
			if !row.noCert {
				writeDeployerSelfFile(t, newCert, newCertText)
			}
			paths := map[string]string{"kube": kube, "newCert": newCert, "newKube": filepath.Join(newDir, "gt-deployer-apply.kubeconfig")}
			files := &deployerSelfFiles{failCopy: paths[row.failCopy], failRename: paths[row.failRename]}
			s := &deployerSelfSwitcher{kubeconfig: kube, sharedCert: shared, copyFile: files.copyFile, rename: files.rename,
				now: func() time.Time { return fixed }}

			err := s.Switch(context.Background(), row.id, newDir)
			if row.wantErr == "" && err != nil {
				t.Fatalf("Switch: %v", err)
			}
			if row.wantErr != "" && (err == nil || !strings.Contains(err.Error(), row.wantErr)) {
				t.Fatalf("Switch error = %v, want one naming %q", err, row.wantErr)
			}
			if row.wantWayBack && !strings.Contains(err.Error(), "the way back is "+backup) {
				t.Errorf("Switch error = %v, want the way back %s", err, backup)
			}
			want := oldKubeText
			if row.moved {
				want = newKubeText
			}
			if got := readDeployerSelfFile(t, kube); got != want {
				t.Errorf("live kubeconfig = %q, want %q", got, want)
			}
			if row.backedUp {
				if got := readDeployerSelfFile(t, backup); got != oldKubeText {
					t.Errorf("backup = %q, want the old kubeconfig", got)
				}
			} else if _, err := os.Stat(backup); !os.IsNotExist(err) {
				t.Errorf("backup exists, want none: %v", err)
			}
			if row.published {
				if got := readDeployerSelfFile(t, shared); got != newCertText {
					t.Errorf("shared certificate = %q, want the new one", got)
				}
				info, err := os.Stat(shared)
				if err != nil {
					t.Fatal(err)
				}
				if mode := info.Mode().Perm(); mode != 0o644 {
					t.Errorf("shared certificate mode = %o, want 644", mode)
				}
			} else if _, err := os.Stat(shared); !os.IsNotExist(err) {
				t.Errorf("shared certificate exists, want none: %v", err)
			}
			for _, p := range files.opened {
				if strings.HasSuffix(p, ".key") {
					t.Errorf("opened %s, want no key file", filepath.Base(p))
				}
			}
		})
	}
}

// TestDeployerSelfSwitcherCopyFile runs the copy the switcher is built with on
// its two failing paths: a missing source and a destination with no directory.
func TestDeployerSelfSwitcherCopyFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "src.crt")
	writeDeployerSelfFile(t, src, "data\n")
	for _, row := range []struct{ name, src, dst string }{
		{"a missing source is an error", filepath.Join(dir, "missing.crt"), filepath.Join(dir, "out.crt")},
		{"a destination with no directory is an error", src, filepath.Join(dir, "no-such-dir", "out.crt")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if err := newDeployerSelfSwitcher().copyFile(row.src, row.dst, 0o644); err == nil {
				t.Fatal("copyFile = nil, want an error")
			}
		})
	}
}
