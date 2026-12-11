package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/polecat/cachevol"
)

// librarySeedClaim seeds one claim's libraries: it lists what the proxy publishes,
// reads the claim's library Job and the key it was applied for, and asks
// librarySeedFreshStep what to do. Only a Job the listing is not current for is
// built from BuildLibraryJob and applied, deleting a completed one first so the
// fill runs again; it records the listing's key as attempted as soon as the
// listing is built, whatever the outcome, and as the known key only when the Job
// is applied or found current, and logs one line with its decision, after the
// work the decision names is done. A failed Job returns errLibrarySeedParked
// with its last log line and applies nothing. Every error names the claim.
func (d *Daemon) librarySeedClaim(ctx context.Context, kubeconfig string, claim cacheTrimClaim, image, namespace string) error {
	if err := d.librarySeedClaimJob(ctx, kubeconfig, claim, image, namespace); err != nil {
		return fmt.Errorf("library seed for the claim %s: %w", claim.ClaimName, err)
	}
	return nil
}

// librarySeedClaimJob is librarySeedClaim's work; its errors do not name the
// claim, which the caller adds.
func (d *Daemon) librarySeedClaimJob(ctx context.Context, kubeconfig string, claim cacheTrimClaim, image, namespace string) error {
	libraries, err := d.librarySeedLibraries(claim.ClaimName)
	if err != nil {
		return err
	}
	published, key, err := d.librarySeedPublished(ctx, libraries)
	if err != nil {
		return err
	}
	d.setLibraryAttemptedKey(key)
	versions := 0
	for _, listed := range published {
		versions += len(listed)
	}
	jobName := cachevol.DefaultLibraryJobName
	state, appliedKey, err := d.libraryJobRead(ctx, kubeconfig, namespace, jobName)
	var statePtr *cacheTrimJobStateKind
	switch {
	case err == nil:
		statePtr = &state
	case strings.Contains(err.Error(), "NotFound"):
		// kubectl's NotFound answer is no Job, the step's one input that applies.
	default:
		return err
	}
	action, err := librarySeedFreshStep(statePtr, appliedKey, key)
	if err != nil {
		if errors.Is(err, errLibrarySeedParked) {
			line := "its logs hold no line"
			// BuildLibraryJob's one container is named libs.
			if last := d.cacheTrimLogLine(ctx, kubeconfig, namespace, jobName, "libs"); last != "" {
				line = last
			}
			d.logLibrarySeedDecision(claim, libraries, versions, "the library Job is failed, so the claim stays parked")
			return fmt.Errorf("the library Job %s: %w: %s", jobName, err, line)
		}
		return err
	}
	if action == librarySeedNothing {
		decision := "the library Job is current"
		if statePtr != nil && *statePtr == cacheTrimJobStateActive {
			decision = "the library Job is still running"
		}
		d.logLibrarySeedDecision(claim, libraries, versions, decision)
		if statePtr != nil && *statePtr == cacheTrimJobStateComplete {
			d.setLibraryKnownKey(key)
		}
		return nil
	}
	job, err := cachevol.BuildLibraryJob(cachevol.LibraryJobInput{
		Name:         jobName,
		Namespace:    namespace,
		Image:        image,
		ClaimName:    claim.ClaimName,
		NodeSelector: claim.NodeSelector,
		Tolerations:  claim.Tolerations,
		Proxy:        libraries.Proxy,
		Modules:      libraries.Modules,
		VersionsKey:  key,
	})
	if err != nil {
		return err
	}
	if action == librarySeedDeleteThenApply {
		if err := d.cacheTrimDeleteJob(ctx, kubeconfig, namespace, jobName); err != nil {
			return err
		}
	}
	if _, stderr, err := d.cacheTrimKubectlRun(ctx, kubeconfig, job.JSON(), cacheTrimApplyArgs(namespace)...); err != nil {
		return fmt.Errorf("applying the library Job %s: %w: %s", jobName, err, cacheTrimFirstLine(string(stderr)))
	}
	decision := "applied the library Job"
	if action == librarySeedDeleteThenApply {
		decision = "re-applied the library Job"
	}
	d.logLibrarySeedDecision(claim, libraries, versions, decision)
	d.setLibraryKnownKey(key)
	return nil
}

// logLibrarySeedDecision logs one librarySeedClaim call's decision: the claim, its
// modules, the number of versions the proxy listed for them and what the seed did.
func (d *Daemon) logLibrarySeedDecision(claim cacheTrimClaim, libraries *agentconfig.SandboxCacheLibraries, versions int, decision string) {
	d.cacheTrimLogf("disk_maintenance: cache trim: the library seed of %s: modules %s, %d version(s): %s", claim.ClaimName, strings.Join(libraries.Modules, ", "), versions, decision)
}

// librarySeedLibraries returns the libraries the sandbox profiles seed into the
// cache claim. A claim no profile seeds, and a claim two profiles seed with
// different libraries, are errors: the seed runs one fill, so none is chosen.
// Two profiles' libraries differ when their proxy, their list address or their
// modules differ (gt-f3mh9m).
func (d *Daemon) librarySeedLibraries(claim string) (*agentconfig.SandboxCacheLibraries, error) {
	profiles, err := d.diskMaintenanceSeams().sandboxes()
	if err != nil {
		return nil, fmt.Errorf("reading the sandbox profiles: %w", err)
	}
	var found *agentconfig.SandboxCacheLibraries
	var owner string
	for _, name := range slices.Sorted(maps.Keys(profiles)) {
		profile := profiles[name]
		if profile.Driver != agentconfig.SandboxDriverKubernetes || profile.KubernetesCacheClaim != claim || profile.CacheLibraries == nil {
			continue
		}
		if found == nil {
			found, owner = profile.CacheLibraries, name
			continue
		}
		if found.Proxy != profile.CacheLibraries.Proxy || found.ListProxy != profile.CacheLibraries.ListProxy || !slices.Equal(found.Modules, profile.CacheLibraries.Modules) {
			return nil, fmt.Errorf("the cache claim %s is seeded with different libraries by the sandbox profiles %s and %s; the seed fills one set, so none is chosen", claim, owner, name)
		}
	}
	if found == nil {
		return nil, fmt.Errorf("no sandbox profile seeds libraries into the cache claim %s", claim)
	}
	return found, nil
}
