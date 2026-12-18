package cmd

import (
	"encoding/base64"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTownDeployerReissueClusterCA: each row asserts the first cluster's CA or the fixed error, and no error carries the client key marker.
func TestTownDeployerReissueClusterCA(t *testing.T) {
	t.Parallel()
	const marker = "SECRET-MARKER"
	const ca = "-----BEGIN CERTIFICATE-----\nCA\n-----END CERTIFICATE-----\n"
	enc := base64.StdEncoding.EncodeToString
	user := "users:\n- name: ops\n  user:\n    client-key-data: " + marker + "\n"
	for _, tc := range []struct {
		name, body, wantErr, want string
	}{
		{name: "good file returns the first cluster CA", body: "clusters:\n- name: prod\n  cluster:\n    certificate-authority-data: " + enc([]byte(ca)) + "\n- name: second\n  cluster:\n    certificate-authority-data: " + enc([]byte("OTHER")) + "\n" + user, want: ca},
		{name: "missing file names the read step", wantErr: "read the kubeconfig: "}, // empty body: no file is written
		{name: "not YAML fails to parse", body: "{ client-key-data: " + marker + "\n", wantErr: "parse the kubeconfig"},
		{name: "empty cluster list has no cluster", body: "clusters: []\n" + user, wantErr: "the kubeconfig has no cluster"},
		{name: "cluster without data", body: "clusters:\n- name: prod\n  cluster:\n    server: https://10.0.0.1:6443\n" + user, wantErr: "the kubeconfig cluster has no certificate-authority-data"},
		{name: "data not base64", body: "clusters:\n- name: prod\n  cluster:\n    certificate-authority-data: " + marker + "!\n" + user, wantErr: "the kubeconfig certificate-authority-data is not base64"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "config")
			if tc.body != "" { // the missing row writes no file
				if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := readClusterCA(path)
			msg := ""
			if err != nil {
				msg = err.Error()
			}
			if strings.Contains(msg, marker) {
				t.Errorf("error %q carries the client key marker", msg)
			}
			switch {
			case tc.body == "":
				if !strings.HasPrefix(msg, tc.wantErr) || !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("error %v; want prefix %q wrapping fs.ErrNotExist", err, tc.wantErr)
				}
			case msg != tc.wantErr || string(got) != tc.want:
				t.Errorf("CA %q, error %q; want CA %q, error %q", got, msg, tc.want, tc.wantErr)
			}
		})
	}
}
