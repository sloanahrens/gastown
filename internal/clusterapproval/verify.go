package clusterapproval

import (
	"fmt"
	"maps"
	"slices"
	"time"
)

// DefaultValidity is the window a record writer should give between approved_at
// and expires_at, so an approval is spent soon after it is given. Verify does
// not enforce it: Verify judges only the record's own ExpiresAt. The hard cap on
// what a record may name is MaxValidity, enforced by ParseRecord in approval.go.
const DefaultValidity = time.Hour

// Verify reports why rec may not authorize an apply of p to the cluster whose
// live resourceVersions are live at now, and returns nil when it may.
func Verify(rec Record, p Plan, live map[string]string, now time.Time) error {
	if err := verifyRecord(rec, p, now); err != nil {
		return err
	}
	// Only the plan's objects are compared: an object the plan does not name
	// is not part of the apply, so its drift cannot invalidate the approval.
	for _, key := range slices.Sorted(maps.Keys(p.Versions)) {
		want := p.Versions[key]
		got, present := live[key]
		if !present {
			return fmt.Errorf("clusterapproval: the live cluster has no object %q", key)
		}
		// The error names the key and never a version value, so the operator
		// re-reads the object rather than diffing values in a log line.
		if got != want {
			return fmt.Errorf("clusterapproval: the live version of %q is not the version the plan names", key)
		}
	}
	return nil
}

// VerifyRollback reports why rec may not authorize a rollback of p at now, and
// returns nil when it may. It takes no live versions on purpose: the apply it
// undoes has already moved every object the plan names, so a live comparison
// would refuse every rollback. What rec authorizes is the plan's digest within
// the record's window.
func VerifyRollback(rec Record, p Plan, now time.Time) error {
	return verifyRecord(rec, p, now)
}

// verifyRecord holds the checks on rec that need no live cluster: the act, the
// cluster, the plan's digest and the record's window. Verify and VerifyRollback
// both run them.
func verifyRecord(rec Record, p Plan, now time.Time) error {
	if rec.Act != ActApplyPlan {
		return fmt.Errorf("clusterapproval: the record's act is %q, not %q", rec.Act, ActApplyPlan)
	}
	if !ValidCluster(rec.Cluster) {
		return fmt.Errorf("clusterapproval: the record's cluster is %q, not %q or %q", rec.Cluster, ClusterControl, ClusterGTSbx)
	}
	// One approval names one cluster; a record for control never authorizes an
	// apply to gt-sbx, even though both are valid names.
	if rec.Cluster != p.Cluster {
		return fmt.Errorf("clusterapproval: the record approves an apply of the %q cluster, not %q", rec.Cluster, p.Cluster)
	}
	if rec.PlanSHA256 != p.SHA256 {
		return fmt.Errorf("clusterapproval: the record approves the plan %q, not %q", rec.PlanSHA256, p.SHA256)
	}
	if now.Before(rec.ApprovedAt) {
		return fmt.Errorf("clusterapproval: the record is not valid until %s", rec.ApprovedAt.Format(time.RFC3339))
	}
	if !now.Before(rec.ExpiresAt) {
		return fmt.Errorf("clusterapproval: the record expired at %s", rec.ExpiresAt.Format(time.RFC3339))
	}
	return nil
}
