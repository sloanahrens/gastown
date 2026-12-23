package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// TestClusterRenderSQLCredential holds --bd-gateway-dolt-sql-credential-secret and
// --bd-gateway-require-dolt-sql-credential: a live render with a bd image sets Values
// from the trimmed name and the requirement, and neither flag leaves both empty.
func TestClusterRenderSQLCredential(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, secret string
		require      bool
		wantSecret   string
		wantRequire  bool
	}{
		{name: "the name flag sets the Secret the gateway runs the sql verb as", secret: " my-sql-cred ", wantSecret: "my-sql-cred"},
		{name: "the requirement flag sets the requirement", require: true, wantRequire: true},
		{name: "neither flag leaves both empty"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := withBdImage(t, clusterRenderFixture(t))
			f.bdGatewayDoltSQLCredentialSecret = tc.secret
			f.bdGatewayRequireDoltSQLCredential = tc.require
			var out bytes.Buffer
			town := clusterRenderTestTown(t)
			v, _, _, err := clusterRenderValues(clusterRenderDepsAt(t, town, &out), f, func() (string, error) { return town, nil })
			if err != nil {
				t.Fatalf("clusterRenderValues: %v", err)
			}
			if v.BdGatewayDoltSQLCredentialSecret != tc.wantSecret {
				t.Errorf("Values.BdGatewayDoltSQLCredentialSecret = %q, want %q", v.BdGatewayDoltSQLCredentialSecret, tc.wantSecret)
			}
			if v.BdGatewayRequireDoltSQLCredential != tc.wantRequire {
				t.Errorf("Values.BdGatewayRequireDoltSQLCredential = %t, want %t", v.BdGatewayRequireDoltSQLCredential, tc.wantRequire)
			}
		})
	}
}

// TestClusterRenderSQLCredentialReplay holds the recorded sql credential: a record
// replays the Secret and the requirement when neither flag is named, a flag named
// false turns the requirement off over a recorded true, and a record without the
// keys loads both empty.
func TestClusterRenderSQLCredentialReplay(t *testing.T) {
	t.Parallel()
	recorded := renderFlagsFixture()
	recorded.bdGatewayDoltSQLCredentialSecret = "my-sql-cred"
	recorded.bdGatewayRequireDoltSQLCredential = true
	path := filepath.Join(t.TempDir(), "render-flags.json")
	if err := saveRenderFlags(path, recorded); err != nil {
		t.Fatalf("saveRenderFlags: %v", err)
	}
	rec, ok, err := loadRenderFlags(path)
	if err != nil || !ok {
		t.Fatalf("loadRenderFlags = (%t, %v), want the saved record", ok, err)
	}
	replay, err := clusterRenderFlags{}.withRecorded(rec, func(string) bool { return false })
	if err != nil || replay.bdGatewayDoltSQLCredentialSecret != "my-sql-cred" || !replay.bdGatewayRequireDoltSQLCredential {
		t.Errorf("replay with no flag named = %q, require %t (%v), want the recorded %q and true", replay.bdGatewayDoltSQLCredentialSecret, replay.bdGatewayRequireDoltSQLCredential, err, "my-sql-cred")
	}
	off := clusterRenderFlags{}
	turned, err := off.withRecorded(rec, func(flag string) bool { return flag == "bd-gateway-require-dolt-sql-credential" })
	if err != nil || turned.bdGatewayRequireDoltSQLCredential {
		t.Errorf("replay with the requirement flag named false = %t (%v), want false", turned.bdGatewayRequireDoltSQLCredential, err)
	}
	if err := os.WriteFile(path, []byte(`{"dir": "/repo/gastown", "out": "/repo/manifests"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, ok, err := loadRenderFlags(path)
	if err != nil || !ok || loaded.bdGatewayDoltSQLCredentialSecret != "" || loaded.bdGatewayRequireDoltSQLCredential {
		t.Errorf("a record with no sql credential keys = %q, require %t (ok %t, %v), want both empty", loaded.bdGatewayDoltSQLCredentialSecret, loaded.bdGatewayRequireDoltSQLCredential, ok, err)
	}
}

// TestClusterRenderSQLCredentialFlagsRegistered reads the render command's own
// registrations: a typo in either flag name, or a default other than an empty name
// and a false requirement, fails here rather than in a render.
func TestClusterRenderSQLCredentialFlagsRegistered(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, def string }{
		{name: "bd-gateway-dolt-sql-credential-secret", def: ""},
		{name: "bd-gateway-require-dolt-sql-credential", def: "false"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fl := townClusterRenderCmd.Flags().Lookup(tc.name)
			if fl == nil {
				t.Fatalf("the render command has no flag %s", tc.name)
			}
			if fl.DefValue != tc.def {
				t.Errorf("flag %s default = %q, want %q", tc.name, fl.DefValue, tc.def)
			}
		})
	}
}

// TestClusterRenderSQLCredentialRefusals holds the two sql credential flags to their
// five refusals, each naming the flag and writing nothing: the name with a rehearsal,
// a blank name, the name with no bd image, and the requirement with no name or with a
// rehearsal.
func TestClusterRenderSQLCredentialRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, secret, flag, refused   string
		require, noBdImage, rehearsal bool
	}{
		{name: "a rehearsal refuses the name", secret: "my-sql-cred", flag: "--bd-gateway-dolt-sql-credential-secret", refused: "is for a live render", rehearsal: true},
		{name: "a blank name is refused", secret: "  ", flag: "--bd-gateway-dolt-sql-credential-secret", refused: "is empty"},
		{name: "no bd image refuses the name", secret: "my-sql-cred", flag: "--bd-gateway-dolt-sql-credential-secret", refused: "needs a bd image", noBdImage: true},
		{name: "the requirement without a name is refused", require: true, flag: "--bd-gateway-require-dolt-sql-credential", refused: "needs --bd-gateway-dolt-sql-credential-secret"},
		{name: "a rehearsal refuses the requirement", require: true, flag: "--bd-gateway-require-dolt-sql-credential", refused: "is for a live render", rehearsal: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := clusterRenderFixture(t)
			if !tc.noBdImage {
				f = withBdImage(t, f)
			}
			if tc.rehearsal {
				f.rehearsal, f.forgeHost, f.confirmStopped = true, "", false
			}
			f.bdGatewayDoltSQLCredentialSecret = tc.secret
			f.bdGatewayRequireDoltSQLCredential = tc.require
			var out bytes.Buffer
			requireErrorNames(t, runClusterRender(clusterRenderTestDeps(t, &out), f), tc.flag, tc.refused)
			if got := outState(f.out); got != "absent" {
				t.Errorf("the refused render left %s: %s", f.out, got)
			}
		})
	}
}

// TestClusterRenderSQLCredentialCreateLines holds the create lines to the Secrets the
// daemon Deployment mounts: a render with the name flag set prints no create line for
// the sql credential Secret and returns no error, since the gateway's volumes are not
// the Deployment's and the Secret is operator-created.
func TestClusterRenderSQLCredentialCreateLines(t *testing.T) {
	t.Parallel()
	f := withBdImage(t, clusterRenderFixture(t))
	f.bdGatewayDoltSQLCredentialSecret = "my-sql-cred"
	var out bytes.Buffer
	town := clusterRenderTestTown(t)
	v, _, townRoot, err := clusterRenderValues(clusterRenderDepsAt(t, town, &out), f, func() (string, error) { return town, nil })
	if err != nil {
		t.Fatalf("clusterRenderValues: %v", err)
	}
	m, err := k8sdaemon.Build(v)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	lines, err := secretCreateLines(m, k8sdaemon.DefaultNamespace, f.configDir, f.openShellConfigDir, townRoot)
	if err != nil {
		t.Fatalf("secretCreateLines: %v", err)
	}
	for _, l := range lines {
		if strings.Contains(l, "my-sql-cred") {
			t.Errorf("secretCreateLines printed a create line for the sql credential Secret: %q", l)
		}
	}
}
