package daemon

import (
	"context"
	"errors"
	"log"
	"strings"
	"testing"
)

// TestBuildCheckoutStartSkip: the skip set passes the start and leaves Ensure
// unreached (even for a short build commit); unset keeps the pod's check.
func TestBuildCheckoutStartSkip(t *testing.T) {
	t.Parallel()
	const skipLine = "the gt source checkout is SKIPPED: this daemon was started with --skip-build-checkout (a rehearsal pod); the build commit was not looked up, no checkout was made and the sandbox policy files were not checked"
	cases := []struct {
		name      string
		skip      bool
		sha       string
		returnErr error
	}{
		{name: "skip set", skip: true, sha: buildCheckoutTestSHA},
		{name: "skip set with a short build commit", skip: true, sha: buildCheckoutTestSHA[:9]},
		{name: "skip unset ensures", sha: buildCheckoutTestSHA},
		{name: "skip unset refuses a failure", sha: buildCheckoutTestSHA, returnErr: errors.New("fetching commit from the bare repo")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			townRoot, checkout := buildCheckoutTown(t)
			rec := &buildCheckoutEnsureRecord{checkout: checkout, returnErr: c.returnErr}
			d := buildCheckoutTestDaemon(t, townRoot, c.sha, nil, rec)
			d.config.SkipBuildCheckout = c.skip
			var logs strings.Builder
			d.logger = log.New(&logs, "", 0)
			if err := d.startBuildCheckout(context.Background()); (err != nil) != (c.returnErr != nil) {
				t.Fatalf("startBuildCheckout = %v, want refusal=%v: an Ensure failure must be refused", err, c.returnErr != nil)
			}
			if want := map[bool]int{true: 0, false: 1}[c.skip]; rec.calls != want {
				t.Fatalf("Ensure called %d times, want %d", rec.calls, want)
			}
			if !c.skip && rec.rev != buildCheckoutTestSHA {
				t.Fatalf("Ensure rev = %q, want the daemon's own full sha %q", rec.rev, buildCheckoutTestSHA)
			}
			if n := strings.Count(logs.String(), skipLine); (n == 1) != c.skip {
				t.Fatalf("skip line logged %d times, want once=%v: %q", n, c.skip, logs.String())
			}
		})
	}
}
