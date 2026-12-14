package attention

import (
	"fmt"
	"slices"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
)

// deployerCertWarnWithin is how close to its not-after time a deployer client
// certificate raises an item, so it is reissued before a deployer refuses the
// request (gt-46awu4).
const deployerCertWarnWithin = 14 * 24 * time.Hour

// DeployerCertReading is one deployer client certificate's published expiry:
// its not-after time, or the reason it could not be read (gt-46awu4).
type DeployerCertReading struct {
	Name     string
	NotAfter time.Time
	Err      string
}

// DeployerCertItems judges the deployer certificate expiry readings at now. A
// non-empty failure raises one medium item and nothing else. Otherwise the apply
// and ops identities each need one reading, and every name is judged alike: a
// missing, unreadable, or doubled reading is medium, a certificate at or past
// its date is high, and one within 14 days is medium (gt-46awu4).
func DeployerCertItems(failure string, certs []DeployerCertReading, now time.Time) []Item {
	if failure != "" {
		return []Item{{
			Key:      RuleHostDeployerCert,
			Kind:     KindHostDeployerCert,
			Severity: SeverityMedium,
			Summary:  fmt.Sprintf("deployer certificate expiry is not readable: %s", failure),
		}}
	}
	names := []string{string(deployercred.IdentityApply), string(deployercred.IdentityOps)}
	for _, c := range certs {
		if !slices.Contains(names, c.Name) {
			names = append(names, c.Name)
		}
	}
	var items []Item
	for _, name := range names {
		var hits []DeployerCertReading
		for _, c := range certs {
			if c.Name == name {
				hits = append(hits, c)
			}
		}
		switch {
		case len(hits) == 0:
			items = append(items, deployerCertNamed(name, SeverityMedium, "has no expiry reading"))
		case len(hits) > 1:
			items = append(items, deployerCertNamed(name, SeverityMedium, "has more than one expiry reading"))
		case hits[0].Err != "" || hits[0].NotAfter.IsZero():
			what := "expiry is unreadable"
			if hits[0].Err != "" {
				what += ": " + hits[0].Err
			}
			items = append(items, deployerCertNamed(name, SeverityMedium, what))
		case !now.Before(hits[0].NotAfter):
			items = append(items, deployerCertNamed(name, SeverityHigh,
				fmt.Sprintf("expired %s", hits[0].NotAfter.UTC().Format(time.RFC3339))))
		case hits[0].NotAfter.Sub(now) <= deployerCertWarnWithin:
			items = append(items, deployerCertNamed(name, SeverityMedium,
				fmt.Sprintf("expires %s; reissue it", hits[0].NotAfter.UTC().Format(time.RFC3339))))
		}
	}
	return items
}

// deployerCertNamed is the item for one identity's certificate, keyed by its
// rule and name (gt-46awu4).
func deployerCertNamed(name string, sev Severity, what string) Item {
	return Item{
		Key:      RuleHostDeployerCert + ":" + name,
		Kind:     KindHostDeployerCert,
		Severity: sev,
		Summary:  fmt.Sprintf("deployer certificate %s %s", name, what),
	}
}
