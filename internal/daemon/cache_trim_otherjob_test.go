package daemon

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/polecat/cachevol"
)

// cacheTrimOtherJob is the hand-run trim Job of gt-wza1zr, not the claim's own.
const cacheTrimOtherJob = cachevol.DefaultTrimJobName + "-gt-other"

// cacheTrimJobItem is one Job of the trim with the given status, as listed.
func cacheTrimJobItem(name, status string) string {
	return `{"kind":"Job","metadata":{"name":"` + name + `","namespace":"` + cacheTrimNamespace + `",` +
		`"labels":{"app.kubernetes.io/name":"polecat-cache-trim","app.kubernetes.io/managed-by":"gt"}},"status":` + status + `}`
}

// cacheTrimJobsJSON is the trim's object listing holding the given Jobs.
func cacheTrimJobsJSON(jobs ...string) string {
	return `{"items":[` + strings.Join(jobs, ",") + `]}`
}

// cacheTrimRunningJobPod is a pod of a trim Job that runs and pulls its image.
func cacheTrimRunningJobPod() cliReply {
	return cacheTrimPodsReply(cacheTrimJobPodJSON("Running", diskMaintNow, "", cacheTrimForgejoPolecat))
}

// TestCacheTrimOtherJobLeavesTheClaimsOwnFailedJobAlone: another trim Job beside
// the claim's failed one leaves it unmarked; gone, the next pass replaces it.
func TestCacheTrimOtherJobLeavesTheClaimsOwnFailedJobAlone(t *testing.T) {
	t.Parallel()
	own := cacheTrimJobItem(cacheTrimJob, `{"conditions":[{"type":"Failed","status":"True"}]}`)
	f := newCacheTrimFixture(t, "", map[string]cliReply{
		cacheTrimExistingVerb:                   {stdout: cacheTrimJobsJSON(own, cacheTrimJobItem(cacheTrimOtherJob, `{"active":1}`))},
		cacheTrimJobPodsVerb(cacheTrimOtherJob): cacheTrimRunningJobPod(),
	})
	if !viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("a pass beside another trim Job = false, want true; log: %s", f.log)
	}
	if runs, marked, parked := f.jobRuns(t), f.d.cacheTrimIsPending(cacheTrimNamespace, cacheTrimClaimName), f.d.cacheTrimParked(cacheTrimNamespace, cacheTrimClaimName); len(runs) != 0 || marked || parked {
		t.Errorf("the pass recorded %+v, or marked or parked the claim; want none; log: %s", runs, f.log)
	}
	for _, verb := range f.verbs() {
		if strings.HasPrefix(verb, "apply ") || strings.HasPrefix(verb, "delete ") {
			t.Errorf("the pass ran %q with another Job running, want neither", verb)
		}
	}
	if logged := f.log.String(); !strings.Contains(logged, cacheTrimOtherJob) {
		t.Errorf("the log does not name the other Job %s: %s", cacheTrimOtherJob, logged)
	}
	f.setOverride(cacheTrimExistingVerb, cliReply{stdout: cacheTrimJobsJSON(own)})
	if !viaJob(t, f, true, map[string]string{}) {
		t.Fatalf("the next pass = false, want true; log: %s", f.log)
	}
	if _, ok := f.indexOf("delete job " + cacheTrimJob + " -n " + cacheTrimNamespace + " --ignore-not-found --wait=true --timeout=60s"); !ok {
		t.Errorf("the next pass did not delete the stale failed Job; calls: %v", f.verbs())
	}
	if applied, parked := f.applied(t), f.d.cacheTrimParked(cacheTrimNamespace, cacheTrimClaimName); len(applied) != 1 || applied[0] != "Job "+cacheTrimJob || parked {
		t.Errorf("the next pass applied %v and parked %v; want the claim's one trim Job and no park", applied, parked)
	}
}

// TestCacheTrimOtherJobOwnJobRunningIsPending: the claim's own Job running is
// pending as today, also beside another trim Job, with either listed first.
func TestCacheTrimOtherJobOwnJobRunningIsPending(t *testing.T) {
	t.Parallel()
	for name, jobs := range map[string][]string{
		"own Job listed first":   {cacheTrimJobItem(cacheTrimJob, `{"active":1}`), cacheTrimJobItem(cacheTrimOtherJob, `{"active":1}`)},
		"other Job listed first": {cacheTrimJobItem(cacheTrimOtherJob, `{"active":1}`), cacheTrimJobItem(cacheTrimJob, `{"active":1}`)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCacheTrimFixture(t, "", map[string]cliReply{
				cacheTrimExistingVerb:                   {stdout: cacheTrimJobsJSON(jobs...)},
				cacheTrimJobPodsVerb(cacheTrimJob):      cacheTrimRunningJobPod(),
				cacheTrimJobPodsVerb(cacheTrimOtherJob): cacheTrimRunningJobPod(),
			})
			if !viaJob(t, f, true, map[string]string{}) {
				t.Fatalf("the claim's own Job running = false, want true; log: %s", f.log)
			}
			if !f.d.cacheTrimIsPending(cacheTrimNamespace, cacheTrimClaimName) {
				t.Errorf("the claim's own Job running set no pending mark")
			}
		})
	}
}
