package attention

import (
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
)

// TestHostDeployerCertKindIsRegistered pins the deployer certificate kind's
// listing, rule, flags and owner (gt-icxlvd).
func TestHostDeployerCertKindIsRegistered(t *testing.T) {
	t.Parallel()

	listed := false
	for _, k := range Kinds() {
		listed = listed || k == KindHostDeployerCert
	}
	if !listed {
		t.Errorf("Kinds() does not list %q", KindHostDeployerCert)
	}
	if got := RuleFor(Item{Kind: KindHostDeployerCert}); got != RuleHostDeployerCert {
		t.Errorf("RuleFor(%q) = %q, want %q", KindHostDeployerCert, got, RuleHostDeployerCert)
	}
	if got := RuleHostDeployerCert; got != "host.deployer_cert_expiring" {
		t.Errorf("RuleHostDeployerCert = %q, want %q", got, "host.deployer_cert_expiring")
	}
	if f, ok := Flags(RuleHostDeployerCert); !ok || f != flagsAsk {
		t.Errorf("Flags(%q) = %+v (found %v), want flagsAsk", RuleHostDeployerCert, f, ok)
	}
	if got := RuleOwner(RuleHostDeployerCert); got != OwnerOverseer {
		t.Errorf("RuleOwner(%q) = %q, want %q", RuleHostDeployerCert, got, OwnerOverseer)
	}
}

// TestDeployerCertItems judges the expiry readings at a fixed now: the 14-day
// edge, the date itself, and every reading that cannot be trusted (gt-46awu4).
func TestDeployerCertItems(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	const day = 24 * time.Hour
	apply := string(deployercred.IdentityApply)
	ops := string(deployercred.IdentityOps)
	far := now.Add(90 * day)
	fresh := []DeployerCertReading{{Name: apply, NotAfter: far}, {Name: ops, NotAfter: far}}
	type want struct {
		key, text string
		sev       Severity
		suffix    bool
	}
	for _, tc := range []struct {
		name    string
		failure string
		certs   []DeployerCertReading
		want    []want
	}{
		{"14 days out raises a medium item naming the date", "", []DeployerCertReading{
			{Name: apply, NotAfter: far}, {Name: ops, NotAfter: now.Add(14 * day)}},
			[]want{{RuleHostDeployerCert + ":" + ops, "2027-01-15T00:00:00Z", SeverityMedium, false}}},
		{"14 days and one second out raises none", "", []DeployerCertReading{
			{Name: apply, NotAfter: far}, {Name: ops, NotAfter: now.Add(14*day + time.Second)}}, nil},
		{"at its date raises a high item", "", []DeployerCertReading{
			{Name: apply, NotAfter: now}, {Name: ops, NotAfter: far}},
			[]want{{RuleHostDeployerCert + ":" + apply, "expired 2027-01-01T00:00:00Z", SeverityHigh, false}}},
		{"a name other than the two identities is judged alike", "", append(fresh,
			DeployerCertReading{Name: "gt-deployer-policy", NotAfter: now.Add(-day)}),
			[]want{{RuleHostDeployerCert + ":gt-deployer-policy", "expired", SeverityHigh, false}}},
		{"a missing name raises a medium item", "", []DeployerCertReading{{Name: apply, NotAfter: far}},
			[]want{{RuleHostDeployerCert + ":" + ops, "has no expiry reading", SeverityMedium, false}}},
		{"an entry with an error raises a medium item", "", []DeployerCertReading{
			{Name: apply, NotAfter: far}, {Name: ops, NotAfter: far, Err: "the probe failed"}},
			[]want{{RuleHostDeployerCert + ":" + ops, "expiry is unreadable: the probe failed", SeverityMedium, false}}},
		{"a zero not-after raises a medium item", "", []DeployerCertReading{
			{Name: apply, NotAfter: far}, {Name: ops}},
			[]want{{RuleHostDeployerCert + ":" + ops, "expiry is unreadable", SeverityMedium, true}}},
		{"two readings for one name raise a medium item", "", append(fresh,
			DeployerCertReading{Name: ops, NotAfter: far}),
			[]want{{RuleHostDeployerCert + ":" + ops, "more than one expiry reading", SeverityMedium, false}}},
		{"a failure raises one medium item and nothing else", "the probe file is unreadable", fresh,
			[]want{{RuleHostDeployerCert, "the probe file is unreadable", SeverityMedium, false}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := DeployerCertItems(tc.failure, tc.certs, now)
			if len(got) != len(tc.want) {
				t.Fatalf("DeployerCertItems returned %d items, want %d: %+v", len(got), len(tc.want), got)
			}
			for i, w := range tc.want {
				matched := strings.Contains(got[i].Summary, w.text)
				if w.suffix {
					matched = strings.HasSuffix(got[i].Summary, w.text)
				}
				if got[i].Key != w.key || got[i].Severity != w.sev || !matched {
					t.Errorf("item %d = key %q severity %q summary %q, want key %q severity %q containing %q",
						i, got[i].Key, got[i].Severity, got[i].Summary, w.key, w.sev, w.text)
				}
			}
		})
	}
}
