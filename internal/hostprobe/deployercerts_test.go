package hostprobe

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestProbesDecodeDeployerCerts: a deployer_certs reading decodes each entry,
// an entry with err keeps the zero NotAfter, a file without the key leaves the
// field nil, and a value that does not decode sets the field's Err while the
// other fields still read.
func TestProbesDecodeDeployerCerts(t *testing.T) {
	t.Parallel()
	want := time.Date(2027, 1, 6, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, fields string
		wantNil      bool
		wantErr      string
	}{
		{
			"one dated entry and one with err",
			`"deployer_certs":{"value":[{"name":"gt-deployer-apply","not_after":"2027-01-06T10:00:00Z"},{"name":"gt-deployer-ops","err":"the certificate file is missing"}],"err":""}`,
			false, "",
		},
		{
			"a file without the key",
			`"mem_free_pct":{"value":94}`,
			true, "",
		},
		{
			"a bad value keeps its neighbours",
			`"deployer_certs":{"value":[{"name":"gt-deployer-apply","not_after":"soon"}]},"mem_free_pct":{"value":94}`,
			false, decodeCause,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := testAt()
			path := writeProbes(t, fmt.Sprintf(`{"v":%d,"at":%q,%s}`, SchemaVersion, now.Format(time.RFC3339), tc.fields))
			got, err := Read(path, now, 3*time.Minute)
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
			if tc.wantNil {
				if got.DeployerCerts != nil {
					t.Errorf("DeployerCerts = %+v, want nil for a file without the key", *got.DeployerCerts)
				}
				return
			}
			if got.DeployerCerts == nil {
				t.Fatalf("DeployerCerts = nil, want the reading the file carries")
			}
			if tc.wantErr != "" {
				if !strings.HasPrefix(got.DeployerCerts.Err, tc.wantErr) {
					t.Errorf("DeployerCerts.Err = %q, want prefix %q", got.DeployerCerts.Err, tc.wantErr)
				}
				if got.MemFreePct.Value != 94 {
					t.Errorf("MemFreePct = %+v, want 94 while the neighbour field has a bad value", got.MemFreePct)
				}
				return
			}
			if got.DeployerCerts.Err != "" {
				t.Errorf("DeployerCerts.Err = %q, want empty", got.DeployerCerts.Err)
			}
			entries := got.DeployerCerts.Value
			if len(entries) != 2 {
				t.Fatalf("DeployerCerts.Value = %+v, want 2 entries", entries)
			}
			if entries[0].Name != "gt-deployer-apply" || !entries[0].NotAfter.Equal(want) || entries[0].Err != "" {
				t.Errorf("entries[0] = %+v, want gt-deployer-apply at %v with no err", entries[0], want)
			}
			if entries[1].Name != "gt-deployer-ops" || entries[1].Err != "the certificate file is missing" || !entries[1].NotAfter.IsZero() {
				t.Errorf("entries[1] = %+v, want gt-deployer-ops with err and the zero time", entries[1])
			}
		})
	}
}
