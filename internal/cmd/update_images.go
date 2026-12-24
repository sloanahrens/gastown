package cmd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/config"
	diskregistry "github.com/steveyegge/gastown/internal/diskmaint/registry"
	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/jobledger"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/update"
	"github.com/steveyegge/gastown/internal/workspace"
)

const (
	// updateImagesTagLength is how much of the commit the images' tag carries.
	updateImagesTagLength = 12
	// updateImagesAccept asks for an image manifest first; an index is accepted
	// so the reader resolves it to its linux/arm64 child instead of reporting a
	// missing tag.
	updateImagesAccept = "application/vnd.oci.image.manifest.v1+json, " +
		"application/vnd.docker.distribution.manifest.v2+json, " +
		"application/vnd.oci.image.index.v1+json, " +
		"application/vnd.docker.distribution.manifest.list.v2+json"
	// updateImagesMaxManifest and updateImagesMaxConfig bound one registry
	// answer, so a registry cannot make the command allocate without limit.
	updateImagesMaxManifest = 1 << 20
	updateImagesMaxConfig   = 4 << 20
	// updateImagesTimeout bounds one registry request.
	updateImagesTimeout = 30 * time.Second
	// updateImagesOS and updateImagesArch are the platform an index resolves
	// to: the sandbox pods and the polecat image run linux/arm64.
	updateImagesOS   = "linux"
	updateImagesArch = "arm64"
	// updateImagesPruneKeepNewest is how many of each image's newest tags the
	// retention plan keeps, on top of the installed and previous pairs and the
	// green refs.
	updateImagesPruneKeepNewest = 20
	// updateImagesPruneMaxDefault is the most tags one --apply run deletes when
	// --max names no other limit.
	updateImagesPruneMaxDefault = 30
	// updateImagesPruneJob is the job ledger job a prune apply records its run
	// under.
	updateImagesPruneJob = "registry_images_prune"
	// updateImagesPruneOutcomeOK and updateImagesPruneOutcomeFailed are two of
	// the outcomes a prune apply run records.
	updateImagesPruneOutcomeOK     = "ok"
	updateImagesPruneOutcomeFailed = "failed"
	// updateImagesPruneOutcomeDeferred is a run whose listing changed under it.
	updateImagesPruneOutcomeDeferred = "deferred"
	// updateImagesPruneOutcomeErrored is a scheduled run whose credential,
	// registry or plan failed before any delete; internal/jobs reads the unknown
	// outcome as failed, which raises job.overdue.
	updateImagesPruneOutcomeErrored = "errored"
	// updateImagesPrunePeriod is how long an ok run schedules before the next
	// apply is due without --if-older-than.
	updateImagesPrunePeriod = 24 * time.Hour
	// updateImagesPruneDueSlack is how long past its --if-older-than age an ok
	// run records as its next due, so a scheduled run is never overdue before
	// it is allowed to start. The CronJob in deploy/k8s/registry-prune.yaml
	// starts hourly and a Job has activeDeadlineSeconds 900, so a run allowed at
	// time t has ended by t plus this.
	updateImagesPruneDueSlack = time.Hour + 15*time.Minute
	// updateImagesPruneTailRuns is how many of the job's newest runs an apply
	// reads from the ledger, across its live file and the rotated one.
	updateImagesPruneTailRuns = 10000
)

// updateImagesSeams are the subcommand's dependencies: the town's registry,
// the viewer credential, the HTTP client and the values-file write. A test
// supplies a fixed registry and a fake HTTP client, so no test reaches the
// host.
type updateImagesSeams struct {
	// FindTownRoot finds the town whose Forgejo serves the registry.
	FindTownRoot func() (string, error)
	// Registry resolves where the town publishes its images.
	Registry    func(townRoot string) (imagevalues.Registry, error)
	Credentials func() (user, token string, err error)
	HTTPClient  *http.Client
	WriteValues func(path string, v imagevalues.Values) error
	// PruneLedger returns the digest install's record the prune plan's
	// installed and previous pairs are read from.
	PruneLedger func(townRoot string) update.PruneLedger
	// PruneGreen reads the sha12 of every green ref of the image rig.
	PruneGreen func(ctx context.Context, townRoot string) (map[string]bool, error)
	// PlanPrune decides the retention plan; production is update.PlanPrune.
	PlanPrune func(in update.PruneInput) (update.PrunePlan, error)
	// PruneLive reads the digests the gt namespace's live workloads run, keyed
	// by digest to the <Kind>/<name> that runs it; production is pruneLiveReader.
	PruneLive func(ctx context.Context) (map[string]string, error)
	// PruneCredentials is the registry bot's login and token, which the prune's
	// delete requests carry; production reads the registry role's token file.
	PruneCredentials func() (user, token string, err error)
	// PruneJobLedger opens the town's job ledger an apply reads its runs from
	// before any request and appends its run to; production is jobledger.NewLedger.
	PruneJobLedger func(townRoot string) (updateImagesPruneRuns, error)
	// Now is the clock an apply run is timed by: it is read before the due
	// check and again when the run is appended. Production is time.Now.
	Now func() time.Time
	// WaitRegistryDNS waits until cluster DNS answers the registry's host with
	// a cluster address before the prune plans, so the first request never goes
	// to a loopback address; production is waitForRegistryDNS. Nil skips the wait.
	WaitRegistryDNS func(ctx context.Context, host string) error
}

// updateImagesPruneRuns is the job ledger as the prune uses it; production is
// *jobledger.Ledger.
type updateImagesPruneRuns interface {
	Tail(job string, n int) ([]jobledger.Run, error)
	Append(run jobledger.Run) error
}

// productionUpdateImagesSeams wires the real town, registry, viewer credential
// and values writer, and the readers the prune plan reads.
func productionUpdateImagesSeams() updateImagesSeams {
	return updateImagesSeamsWithTokenPath(forgejo.TokenPath)
}

// updateImagesSeamsWithTokenPath is productionUpdateImagesSeams over a token
// path lookup, so a test drives which bot's file each credential reader names.
func updateImagesSeamsWithTokenPath(tokenPath func(role string) (string, error)) updateImagesSeams {
	return updateImagesSeams{
		FindTownRoot: workspace.FindFromCwdOrError,
		Registry:     townImageRegistry,
		Credentials:  viewerCredentialReader(tokenPath),
		HTTPClient:   &http.Client{Timeout: updateImagesTimeout},
		WriteValues:  imagevalues.Write,
		PruneLedger: func(townRoot string) update.PruneLedger {
			return update.FileImageLedger{Dir: update.Dir(townRoot)}
		},
		PruneGreen: productionPruneGreen,
		PlanPrune:  update.PlanPrune,
		// The prune keeps the digest each live workload of the gt namespace
		// runs, so deleting a tag never stops a running workload.
		PruneLive: pruneLiveReader(maintExecRun),
		// The delete requests need the bot that may write packages, not the
		// read-only viewer the plan's reads use.
		PruneCredentials: pruneCredentialReader(tokenPath),
		PruneJobLedger: func(townRoot string) (updateImagesPruneRuns, error) {
			return jobledger.NewLedger(townRoot)
		},
		Now: time.Now,
		// The prune waits for cluster DNS before its first request, since a pod
		// just after boot can resolve forgejo to the host's loopback entry.
		WaitRegistryDNS: waitForRegistryDNS,
	}
}

// pruneCredentialReader reads the registry bot's login and token, which the
// prune's delete requests carry; the plan's reads use the read-only viewer.
func pruneCredentialReader(tokenPath func(role string) (string, error)) func() (user, token string, err error) {
	return roleCredentialReader(tokenPath, config.ForgejoRoleRegistry)
}

// viewerCredentialReader reads the read-only viewer bot's login and token from
// its token file.
func viewerCredentialReader(tokenPath func(role string) (string, error)) func() (user, token string, err error) {
	return roleCredentialReader(tokenPath, config.ForgejoRoleViewer)
}

// roleCredentialReader reads role's bot login and token from its token file;
// neither value reaches an error. The token path lookup is passed in, so a test
// drives both refusals.
func roleCredentialReader(tokenPath func(role string) (string, error), role string) func() (user, token string, err error) {
	return func() (string, string, error) {
		path, err := tokenPath(role)
		if err != nil {
			return "", "", err
		}
		return forgejo.ReadCredentialFile(path)
	}
}

// TownImageRegistry is the exported seam over townImageRegistry, so a test in
// another package holds a fixture town to the registry this command reads.
func TownImageRegistry(townRoot string) (imagevalues.Registry, error) {
	return townImageRegistry(townRoot)
}

// townImageRegistry resolves the registry the town's images live in: the
// Forgejo host and owner of the first rig patrols.tier_sweep.image_rigs names,
// the rigs whose fully green sweep publishes a green ref for the image build
// (gt-gg9hv.61). It reads the rig's Forgejo the way the rest of the town does
// (rig.ResolveForgejoConfig), so a fork's host and owner stay in its own config
// and this package types neither.
func townImageRegistry(townRoot string) (imagevalues.Registry, error) {
	rigName, fc, err := townImageRigForgejo(townRoot)
	if err != nil {
		return imagevalues.Registry{}, err
	}
	remote := strings.TrimSpace(fc.RemoteURL)
	u, err := url.Parse(remote)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return imagevalues.Registry{}, fmt.Errorf("rig %s's merge_queue.forgejo.remote_url is not a URL with a scheme and host, so there is no registry to read", rigName)
	}
	owner, _, err := land.RepoFromRemoteURL(remote)
	// A rig whose registry bot writes only its own namespace names that account
	// here; the remote's owner is the default (gt-69fgg3). A named account also
	// stands in for a remote that names no owner, so the remote's owner is
	// required only when no account is named (gt-5m3ai1).
	registryOwner := strings.TrimSpace(fc.RegistryOwner)
	switch {
	case registryOwner != "":
		owner = registryOwner
	case err != nil:
		// The remote URL can carry a credential in its user info, so the
		// helper's text, which repeats it, stays out of this error (gt-atcddq).
		// A URL that reached here and names no repository is one.
		return imagevalues.Registry{}, fmt.Errorf("rig %s's merge_queue.forgejo.remote_url names no owner and repository, so there is no registry to read", rigName)
	}
	registry := imagevalues.Registry{Scheme: u.Scheme, Host: u.Host, Owner: owner}
	if err := registry.Validate(); err != nil {
		if registryOwner != "" {
			return imagevalues.Registry{}, fmt.Errorf("rig %s's merge_queue.forgejo.registry_owner names no usable registry: %w", rigName, err)
		}
		return imagevalues.Registry{}, err
	}
	return registry, nil
}

// townImageRigForgejo names the rig whose fully green sweep publishes the green
// refs for the image build, the first rig patrols.tier_sweep.image_rigs names,
// and returns that rig's Forgejo settings, which carry a remote URL.
func townImageRigForgejo(townRoot string) (string, *config.ForgejoConfig, error) {
	patrol, err := loadUpdatePatrolConfig(townRoot)
	if err != nil {
		return "", nil, fmt.Errorf("reading the daemon settings: %w", err)
	}
	known, err := knownRigNames(townRoot)
	if err != nil {
		return "", nil, err
	}
	var sweep *config.TierSweepConfig
	if patrol != nil && patrol.Patrols != nil {
		sweep = patrol.Patrols.TierSweep
	}
	rigs, err := sweep.TierSweepImageRigs(known)
	if err != nil {
		return "", nil, err
	}
	if len(rigs) == 0 {
		return "", nil, errors.New("the town names no rig to build images in: set patrols.tier_sweep.image_rigs to the rigs whose green sweep publishes a green ref for the image build")
	}
	rigName := rigs[0]
	fc, err := rig.ResolveForgejoConfigWithError(updateImagesRepoFile, townRoot, rigName)
	if err != nil {
		return "", nil, fmt.Errorf("reading rig %s's Forgejo settings: %w", rigName, err)
	}
	if fc == nil || strings.TrimSpace(fc.RemoteURL) == "" {
		return "", nil, fmt.Errorf("rig %s names no merge_queue.forgejo.remote_url, so the town has no Forgejo registry to read images from", rigName)
	}
	return rigName, fc, nil
}

// productionPruneGreen reads the green refs of the image rig's repository, the
// one its Forgejo remote names, with the viewer token.
func productionPruneGreen(ctx context.Context, townRoot string) (map[string]bool, error) {
	rigName, fc, err := townImageRigForgejo(townRoot)
	if err != nil {
		return nil, err
	}
	return pruneGreenRefs(ctx, rigName, strings.TrimSpace(fc.RemoteURL), "")
}

// pruneGreenRefs reads the green refs of the repository remote names, through
// the Forgejo API root the remote implies. An empty tokenPath reads the viewer
// role's own token file; a test names one under its temporary directory. The
// refs are pushed to the remote's owner and repository, which the registry's
// owner may not be. The remote URL can carry a credential in its user info, so
// its text stays out of these errors (gt-atcddq).
func pruneGreenRefs(ctx context.Context, rigName, remote, tokenPath string) (map[string]bool, error) {
	ru, err := url.Parse(remote)
	if err != nil {
		return nil, fmt.Errorf("rig %s's merge_queue.forgejo.remote_url is not a URL, so its green refs cannot be read", rigName)
	}
	apiBase, err := land.APIBaseFromRemoteURL(remote)
	if err != nil {
		return nil, fmt.Errorf("rig %s's merge_queue.forgejo.remote_url has no scheme and host, so its green refs cannot be read", rigName)
	}
	owner, repo, err := land.RepoFromRemoteURL(remote)
	if err != nil {
		return nil, fmt.Errorf("rig %s's merge_queue.forgejo.remote_url names no owner and repository, so its green refs cannot be read", rigName)
	}
	plaintextHost := forgejo.PlaintextHostOf(ru.Scheme, ru.Host)
	opts := []forgejo.Option{
		forgejo.WithBaseURL(apiBase),
		forgejo.WithHTTPClient(&http.Client{Timeout: updateImagesTimeout}),
		forgejo.WithRequestGuard(func(u *url.URL) error {
			return imagevalues.CheckCredentialTransport(u, plaintextHost)
		}),
	}
	if tokenPath != "" {
		opts = append(opts, forgejo.WithTokenFile(tokenPath))
	}
	client, err := forgejo.NewClient(config.ForgejoRoleViewer, opts...)
	if err != nil {
		return nil, fmt.Errorf("reading the viewer's Forgejo token: %w", err)
	}
	return update.ReadGreenRefs(ctx, client, owner, repo)
}

// newUpdateImagesPruneCmd builds `gt update images prune`: the registry
// retention plan, printed, or with --apply deleted at most --max tags of it.
func newUpdateImagesPruneCmd(seams updateImagesSeams) *cobra.Command {
	var apply bool
	var maxDeletes int
	var registryTokenFile string
	var ifOlderThan time.Duration
	var keepDigests []string
	c := &cobra.Command{
		Use:   "prune",
		Short: "Print the registry retention plan for the gastown images; --apply deletes a capped number of its tags",
		Long: fmt.Sprintf(`Print the registry retention plan for the gastown images; --apply deletes a capped number of its tags.

The plan reads the digest install's record for the installed and previous
pairs, the registry's tags of the daemon, polecat and bd images, the live
workloads of the gt namespace, and the green refs of the image rig. For each
image it prints every tag the plan keeps and
every tag it would delete, one line each with its reason, then the counts.

A tag is kept by the first rule that names it, in this order: the digest named
by --keep-digest, the installed pair, the previous pair, the bd-image keep when
the installed pair names no bd digest, a live workload, a green ref, and one of
the newest %d tags by push time. A tag that shares its digest with a kept tag
is kept too. The rules are documented on PlanPrune in internal/update/prune.go.

--keep-digest sha256:<hex> keeps the tag whose manifest digest it names, whatever
the other rules say; the flag repeats. Each value must be sha256: and 64 lowercase
hex digits, or the run is refused before any request. A digest no listed tag of
the three images has refuses the run. The plan gives such a tag the reason "named
by --keep-digest".

For each image it then prints the bytes a delete would free: the layers held
only by its deleted tags, each counted once. The figure is additional output;
a tag whose manifest cannot be read leaves its image's figure out and is named
in a "bytes unknown" line. Forgejo's own cleanup must run before the disk
returns.

With --apply the command plans as above and then deletes the plan's tags instead
of printing the plan, at most --max of them, newest candidate first. It reads the
registry bot's credential file before any request, so a missing file refuses the
run with nothing sent. Before each delete it re-checks that tag against the
install record and the green refs, and it stops at the first refused delete. It
prints one line per deleted tag and then the counts of deleted and skipped tags:
deleted tags, not the bytes they held. A skipped tag or a refused delete exits
non-zero.

The command fails closed: a read or plan that fails exits non-zero and prints
no line, so nothing is deleted. Without --apply nothing changes.

With --apply, --registry-token-file <path> reads the registry bot's credential
from that file instead of the config directory, so the run can be made by hand
on a machine that holds the file. The file is read before any request; a missing
or unreadable file refuses the run, naming the file and never a value. The flag
is refused without --apply.

With --apply, --if-older-than <duration> sets when an apply is due: an ok run is
due that long after it ends, 24h without the flag. With the flag an apply runs
only when the last ok run ended longer ago than that: a younger ok run prints one
line and exits zero, and a newest run that failed exits non-zero, naming the run,
until a person runs the command without the flag. An ok run records as its next
due its end plus that age plus the scheduling slack, so the recorded time is the
deadline by which the next scheduled run must have ended, not the first time one
may start. It needs --apply and a positive duration; a zero or negative value is
refused.`, updateImagesPruneKeepNewest),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runUpdateImagesPrune(cmd, seams, apply, maxDeletes, registryTokenFile, ifOlderThan, keepDigests)
		},
	}
	c.Flags().BoolVar(&apply, "apply", false, "Delete the plan's tags, at most --max of them")
	c.Flags().IntVar(&maxDeletes, "max", updateImagesPruneMaxDefault, "With --apply, the most tags one run deletes")
	c.Flags().StringVar(&registryTokenFile, "registry-token-file", "", "With --apply, read the registry bot's credential from this file instead of the config directory")
	c.Flags().DurationVar(&ifOlderThan, "if-older-than", 0, "With --apply, an ok run is due this long after it ends (default 24h); its recorded next due adds the scheduling slack")
	c.Flags().StringArrayVar(&keepDigests, "keep-digest", nil, "Keep the tag whose manifest digest is this sha256:<hex>; repeats")
	return c
}

// runUpdateImagesPrune plans the retention and prints it, or with apply deletes
// the plan's candidates. Nothing is printed unless every read and the plan
// succeed. A --registry-token-file given replaces the apply run's registry bot
// credential with that file's; the flag is refused without apply, since nothing
// else reads a credential with write access. --if-older-than is refused without
// apply, and a zero or negative age is refused, before any request. Each
// --keep-digest value is checked the same way, before any request.
func runUpdateImagesPrune(cmd *cobra.Command, seams updateImagesSeams, apply bool, maxDeletes int, registryTokenFile string, ifOlderThan time.Duration, keepDigests []string) error {
	// The flag is read by whether it was given, never by its value: an operator
	// whose --registry-token-file expands to an empty path is refused, not
	// quietly handed the config directory's credential instead.
	if cmd.Flags().Changed("registry-token-file") {
		if !apply {
			return fmt.Errorf("gt update images prune: %w: --registry-token-file is read only with --apply", update.ErrPruneApplyRefused)
		}
		seams.PruneCredentials = func() (user, token string, err error) {
			return forgejo.ReadCredentialFile(registryTokenFile)
		}
	}
	// --if-older-than is read by whether it was given, so a zero given by hand is
	// refused rather than read as "not given".
	if cmd.Flags().Changed("if-older-than") {
		switch {
		case !apply:
			return fmt.Errorf("gt update images prune: %w: --if-older-than is read only with --apply", update.ErrPruneApplyRefused)
		case ifOlderThan <= 0:
			return fmt.Errorf("gt update images prune: %w: --if-older-than %s is not a positive duration", update.ErrPruneApplyRefused, ifOlderThan)
		}
	}
	for _, d := range keepDigests {
		if err := update.CheckPruneKeepDigest(d); err != nil {
			return fmt.Errorf("gt update images prune: %w", err)
		}
	}
	if apply {
		return runUpdateImagesPruneApply(cmd, seams, maxDeletes, ifOlderThan, keepDigests)
	}
	plan, reader, err := planUpdateImagesPrune(cmd.Context(), seams, keepDigests)
	if err != nil {
		return fmt.Errorf("gt update images prune: %w", err)
	}
	figures, err := reader.PruneBytes(cmd.Context(), plan)
	if err != nil {
		return fmt.Errorf("gt update images prune: %w", err)
	}
	writeUpdateImagesPrunePlan(cmd.OutOrStdout(), plan, figures)
	return nil
}

// runUpdateImagesPruneApply deletes the plan's candidates, at most maxDeletes of
// them. A negative maxDeletes is refused before any read. The job ledger is
// read before the credential, so a ledger that cannot be opened or read refuses
// the run with no request sent. With --if-older-than a run that is not due, or
// that follows a failed run, parks before the credential. The registry bot's
// credential is read before the plan, so a missing file makes no request; a
// credential, registry or plan that fails ends the run before any delete, and
// under --if-older-than records one errored run (deferred when the listing
// changed). The deleted lines print as each delete succeeds, and the skipped
// lines and counts print even when a delete fails, so a run that stops names
// what it changed. Every run that
// reaches the deletes appends its run; an append that fails joins the run's
// error rather than hiding it.
func runUpdateImagesPruneApply(cmd *cobra.Command, seams updateImagesSeams, maxDeletes int, ifOlderThan time.Duration, keepDigests []string) error {
	ctx := cmd.Context()
	// A negative --max is refused before any read, so a mistyped flag sends no
	// request at all.
	if maxDeletes < 0 {
		return fmt.Errorf("gt update images prune: %w: the delete limit is %d", update.ErrPruneApplyRefused, maxDeletes)
	}
	if err := validateUpdateImagesPruneSeams(seams); err != nil {
		return fmt.Errorf("gt update images prune: %w", err)
	}
	townRoot, err := seams.FindTownRoot()
	if err != nil {
		return fmt.Errorf("gt update images prune: finding the town root: %w", err)
	}
	// The job ledger is read before the credential and any request: a ledger
	// that cannot be opened or read sends nothing.
	ledger, err := seams.PruneJobLedger(townRoot)
	if err != nil {
		return fmt.Errorf("gt update images prune: opening the job ledger: %w", err)
	}
	runs, err := ledger.Tail(updateImagesPruneJob, updateImagesPruneTailRuns)
	if err != nil {
		return fmt.Errorf("gt update images prune: reading the job ledger: %w", err)
	}
	// The tail is oldest first: the newest run decides whether a failure parks
	// the job, and the newest ok run carries the due a failed run keeps.
	var newest, lastGood *jobledger.Run
	for i := len(runs) - 1; i >= 0; i-- {
		if newest == nil {
			newest = &runs[i]
		}
		if runs[i].Outcome == updateImagesPruneOutcomeOK {
			lastGood = &runs[i]
			break
		}
	}
	started := seams.Now()
	// fail is the one exit a run takes when it fails before any delete: under
	// --if-older-than it records the run errored, or deferred when the listing
	// changed, due the last ok run's due plus an hour, and joins a failed append
	// to err. Without the flag it returns err and records nothing.
	fail := func(err error) error {
		if ifOlderThan <= 0 {
			return err
		}
		ended := seams.Now()
		due := ended.Add(updateImagesPruneDueSlack)
		if lastGood != nil && lastGood.NextDue != nil {
			due = lastGood.NextDue.Add(time.Hour)
		}
		outcome := updateImagesPruneOutcomeErrored
		if errors.Is(err, update.ErrListingChanged) {
			outcome = updateImagesPruneOutcomeDeferred
		}
		run := jobledger.Run{Job: updateImagesPruneJob, StartedAt: started, EndedAt: ended, Outcome: outcome, NextDue: &due,
			Stats: map[string]int64{"deleted": 0, "skipped": 0}}
		return errors.Join(err, ledger.Append(run))
	}
	// A newest failed run parks the job, and a young ok run is not due, before the
	// credential is read; without the flag neither applies.
	if ifOlderThan > 0 {
		if newest != nil && newest.Outcome == updateImagesPruneOutcomeFailed {
			return fmt.Errorf("gt update images prune: the newest recorded run of %s failed, ending %s; nothing is deleted until a person runs the command without --if-older-than",
				updateImagesPruneJob, newest.EndedAt.Format(time.RFC3339))
		}
		if lastGood != nil && started.Sub(lastGood.EndedAt) < ifOlderThan {
			fmt.Fprintf(cmd.OutOrStdout(), "the last ok run of %s ended %s ago, younger than --if-older-than %s; nothing deleted\n",
				updateImagesPruneJob, started.Sub(lastGood.EndedAt).Round(time.Second), ifOlderThan)
			return nil
		}
	}
	user, token, err := seams.PruneCredentials()
	if err != nil {
		return fail(fmt.Errorf("gt update images prune: reading the registry bot's credential: %w", err))
	}
	registry, err := seams.Registry(townRoot)
	if err != nil {
		return fail(fmt.Errorf("gt update images prune: %w", err))
	}
	if err := registry.Validate(); err != nil {
		return fail(fmt.Errorf("gt update images prune: %w", err))
	}
	plan, _, err := planUpdateImagesPruneAt(ctx, seams, townRoot, keepDigests)
	if err != nil {
		// A publish during the read is normal: a scheduled run records it as
		// deferred, one missed slot. Any other plan error records errored, so
		// the job raises; both exit with the error and keep the last ok due.
		return fmt.Errorf("gt update images prune: %w", fail(err))
	}
	green := func() (map[string]bool, error) { return seams.PruneGreen(ctx, townRoot) }
	recheck := update.PruneRecheck(seams.PruneLedger(townRoot), green, updateImagesPruneKeepNewest)
	del := func(ctx context.Context, e update.PruneEntry) error {
		if err := update.DeletePruneTag(ctx, seams.HTTPClient, registry, plaintextHostOf(registry), user, token, e.Image, e.Tag); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "deleted %s:%s\n", e.Image, e.Tag)
		return nil
	}
	res, applyErr := update.ApplyPrune(ctx, plan, maxDeletes, recheck, del)
	// The result is written first: a delete that fails still leaves the skipped
	// lines and the counts printed for the deletes that already succeeded.
	writeUpdateImagesPruneApply(cmd.OutOrStdout(), res)
	// A run is ok only when nothing was skipped or refused. The append follows
	// the deletes, so its failure joins an apply error rather than hiding it.
	run := updateImagesPruneRun(started, seams.Now(), applyErr == nil && !res.Failed, ifOlderThan, lastGood, res)
	if err := ledger.Append(run); err != nil {
		return fmt.Errorf("gt update images prune: recording the run in the job ledger: %w", errors.Join(applyErr, err))
	}
	if applyErr != nil {
		return fmt.Errorf("gt update images prune: %w", applyErr)
	}
	if res.Failed {
		return fmt.Errorf("gt update images prune: the re-check kept %d of the %d tags the plan named for delete", len(res.Skipped), len(plan.Delete))
	}
	return nil
}

// writeUpdateImagesPruneApply prints the skipped tags, then the counts of
// deleted and skipped tags. The deleted lines are already printed as each
// delete succeeded. The counts name deleted tags and never the bytes they held,
// since Forgejo's own cleanup must run before the disk returns.
func writeUpdateImagesPruneApply(w io.Writer, res update.PruneApplyResult) {
	for _, s := range res.Skipped {
		fmt.Fprintf(w, "skipped %s:%s: %v\n", s.Entry.Image, s.Entry.Tag, s.Err)
	}
	fmt.Fprintf(w, "deleted %d, skipped %d (deleted tags, not freed bytes)\n", len(res.Deleted), len(res.Skipped))
}

// updateImagesPruneRun is the job ledger run one prune apply records. An ok run
// is due ifOlderThan after it ends, or a day when that is zero, plus
// updateImagesPruneDueSlack, so its recorded time is the deadline by which the
// next scheduled run must have ended rather than the first time one may start.
// A failed run keeps the due time the last ok run set, because a failure must not
// push back the retry the schedule expects. With no ok run, or one that set no
// due time, a failed run is due at its own end (gt-ery4np).
func updateImagesPruneRun(started, ended time.Time, ok bool, ifOlderThan time.Duration, lastGood *jobledger.Run, res update.PruneApplyResult) jobledger.Run {
	run := jobledger.Run{
		Job:       updateImagesPruneJob,
		StartedAt: started,
		EndedAt:   ended,
		Outcome:   updateImagesPruneOutcomeFailed,
		Stats: map[string]int64{
			"deleted": int64(len(res.Deleted)),
			"skipped": int64(len(res.Skipped)),
		},
	}
	due := ended
	switch {
	case ok:
		run.Outcome = updateImagesPruneOutcomeOK
		if ifOlderThan <= 0 {
			ifOlderThan = updateImagesPrunePeriod
		}
		due = ended.Add(ifOlderThan + updateImagesPruneDueSlack)
	case lastGood != nil && lastGood.NextDue != nil:
		due = *lastGood.NextDue
	}
	run.NextDue = &due
	return run
}

// planUpdateImagesPrune reads the three inputs the planner decides on and plans
// retention over them. Every read is a GET to the registry or the forge. A read
// or plan that fails returns its error and no plan. The reader comes back with
// the plan, so the bytes step reads the manifests through the same wiring.
// keepDigests are the --keep-digest values, already checked by the caller.
func planUpdateImagesPrune(ctx context.Context, seams updateImagesSeams, keepDigests []string) (update.PrunePlan, update.PruneRegistryReader, error) {
	if err := validateUpdateImagesPruneSeams(seams); err != nil {
		return update.PrunePlan{}, update.PruneRegistryReader{}, err
	}
	townRoot, err := seams.FindTownRoot()
	if err != nil {
		return update.PrunePlan{}, update.PruneRegistryReader{}, fmt.Errorf("finding the town root: %w", err)
	}
	return planUpdateImagesPruneAt(ctx, seams, townRoot, keepDigests)
}

// planUpdateImagesPruneAt is planUpdateImagesPrune over a town root already
// found, so an --apply run reads the town once for its plan and its deletes. Its
// callers validate the seams first.
func planUpdateImagesPruneAt(ctx context.Context, seams updateImagesSeams, townRoot string, keepDigests []string) (update.PrunePlan, update.PruneRegistryReader, error) {
	installed, previous, err := update.ReadPrunePairs(seams.PruneLedger(townRoot))
	if err != nil {
		return update.PrunePlan{}, update.PruneRegistryReader{}, err
	}
	registry, err := seams.Registry(townRoot)
	if err != nil {
		return update.PrunePlan{}, update.PruneRegistryReader{}, err
	}
	if err := registry.Validate(); err != nil {
		return update.PrunePlan{}, update.PruneRegistryReader{}, err
	}
	if seams.WaitRegistryDNS != nil {
		if err := seams.WaitRegistryDNS(ctx, registry.Host); err != nil {
			return update.PrunePlan{}, update.PruneRegistryReader{}, err
		}
	}
	// The redirect rule is the one the image reads hold: a redirect that leaves
	// the first endpoint is refused, so the credential never follows it.
	client := *seams.HTTPClient
	client.CheckRedirect = imagevalues.SameEndpointRedirect
	// The packages listing carries no digest, so each tag's digest is read from
	// the registry the way gt update images reads the digest it records: the
	// planner then compares like with like.
	reader := update.PruneRegistryReader{
		Base:          registry.BaseURL(),
		Owner:         registry.Owner,
		PlaintextHost: plaintextHostOf(registry),
		Doer:          &client,
		Credentials:   seams.Credentials,
		Digest: func(ctx context.Context, user, token, image, tag string) (string, bool, error) {
			return imagevalues.TagDigest(ctx, &client, registry, plaintextHostOf(registry), user, token, image, tag)
		},
	}
	tags, err := reader.Images(ctx)
	if err != nil {
		return update.PrunePlan{}, update.PruneRegistryReader{}, err
	}
	green, err := seams.PruneGreen(ctx, townRoot)
	if err != nil {
		return update.PrunePlan{}, update.PruneRegistryReader{}, err
	}
	// The live workloads are read before the plan: a reader that fails ends the
	// run with no plan, so no tag is judged without knowing what is running.
	live, err := seams.PruneLive(ctx)
	if err != nil {
		return update.PrunePlan{}, update.PruneRegistryReader{}, err
	}
	keep := map[string]bool{}
	for _, d := range keepDigests {
		keep[d] = true
	}
	plan, err := seams.PlanPrune(update.PruneInput{
		Images:      tags,
		Installed:   installed,
		Previous:    previous,
		Live:        live,
		Green:       green,
		KeepNewest:  updateImagesPruneKeepNewest,
		KeepDigests: keep,
	})
	if err != nil {
		return update.PrunePlan{}, update.PruneRegistryReader{}, err
	}
	return plan, reader, nil
}

// validateUpdateImagesPruneSeams refuses a prune that would report a plan over a
// read it never made. Its errors carry no command prefix: runUpdateImagesPrune
// adds it once, so a refusal names the command a single time.
func validateUpdateImagesPruneSeams(s updateImagesSeams) error {
	switch {
	case s.FindTownRoot == nil:
		return errors.New("no town lookup is wired")
	case s.Registry == nil:
		return errors.New("no registry is wired")
	case s.Credentials == nil:
		return errors.New("no credential reader is wired")
	case s.HTTPClient == nil:
		return errors.New("no HTTP client is wired")
	case s.PruneLedger == nil:
		return errors.New("no digest install record is wired")
	case s.PruneGreen == nil:
		return errors.New("no green refs reader is wired")
	case s.PlanPrune == nil:
		return errors.New("no retention planner is wired")
	case s.PruneLive == nil:
		return errors.New("no live workload reader is wired")
	case s.PruneCredentials == nil:
		return errors.New("no registry bot credential reader is wired")
	case s.PruneJobLedger == nil:
		return errors.New("no job ledger is wired")
	case s.Now == nil:
		return errors.New("no clock is wired")
	}
	return nil
}

// writeUpdateImagesPrunePlan prints the plan image by image, in the order the
// gastown images are named and then every other image the plan names, in the
// order it first appears: the keep lines, the delete lines with their reasons,
// then the image's counts and its bytes figure. Every entry of the plan is
// printed and counted, so the total is the plan's own, whatever image an entry
// names. The bytes step makes a figure for the three gastown images only, so an
// image outside them prints its figure as left out. The total follows the last
// image.
func writeUpdateImagesPrunePlan(w io.Writer, plan update.PrunePlan, figures update.PruneFigures) {
	images := []string{imagevalues.DaemonImage, imagevalues.PolecatImage, imagevalues.BdImage}
	named := map[string]bool{
		imagevalues.DaemonImage:  true,
		imagevalues.PolecatImage: true,
		imagevalues.BdImage:      true,
	}
	for _, entries := range [][]update.PruneEntry{plan.Keep, plan.Delete} {
		for _, e := range entries {
			if !named[e.Image] {
				named[e.Image] = true
				images = append(images, e.Image)
			}
		}
	}
	var keep, del int
	for _, image := range images {
		var k, d int
		for _, e := range plan.Keep {
			if e.Image == image {
				fmt.Fprintf(w, "%-6s %s:%s %s: %s\n", "keep", e.Image, e.Tag, e.Digest, e.Reason)
				k++
			}
		}
		for _, e := range plan.Delete {
			if e.Image == image {
				fmt.Fprintf(w, "%-6s %s:%s %s: %s\n", "delete", e.Image, e.Tag, e.Digest, e.Reason)
				d++
			}
		}
		fmt.Fprintf(w, "%s: keep %d, delete %d\n", image, k, d)
		writeUpdateImagesPruneFigure(w, image, figures.Images[image])
		keep += k
		del += d
	}
	// A kept tag that cannot be read is named once, after the last image's
	// counts, since it leaves every image's figure out.
	for _, ref := range figures.KeptUnknown {
		fmt.Fprintf(w, "bytes unknown: %s\n", ref)
	}
	fmt.Fprintf(w, "total: keep %d, delete %d; nothing is deleted by this command\n", keep, del)
}

// writeUpdateImagesPruneFigure prints the bytes line of one image's delete: the
// figure when every manifest it sums was read; a figure that cannot be summed
// prints its reason in place of the figure; otherwise the figure is left out,
// with one bytes unknown line per deleted tag whose manifest could not be read.
func writeUpdateImagesPruneFigure(w io.Writer, image string, f update.PruneFigure) {
	switch {
	case f.Err != nil:
		fmt.Fprintf(w, "%s: bytes unknown: %v\n", image, f.Err)
	case !f.Known:
		fmt.Fprintf(w, "%s: figure left out\n", image)
		for _, ref := range f.Unknown {
			fmt.Fprintf(w, "bytes unknown: %s\n", ref)
		}
	default:
		fmt.Fprintf(w, "%s: would free about %.2f GB (layers held only by the deleted tags; Forgejo's own cleanup must run before disk returns)\n", image, float64(f.Bytes)/1e9)
	}
}

// updateImagesRepoFile opens a rig's repository to read its repo-committed
// settings tier: production git, which a test's fixture town never reaches
// because a rig with no .repo.git has no tier there to read.
func updateImagesRepoFile(path string) rig.RepoFileReader { return git.NewGit(path) }

// newUpdateImagesCmd builds `gt update images` over seams.
func newUpdateImagesCmd(seams updateImagesSeams) *cobra.Command {
	var sha, out string
	var withBd bool
	c := &cobra.Command{
		Use:   "images",
		Short: "Record the daemon and polecat image digests for one green commit",
		Long: `Record the daemon and polecat image digests for one green commit.

The command reads the town's Forgejo registry for both images at the tag
<sha12> and writes them as a values file. It refuses a pair that does not
belong together: a missing tag, a registry error, a digest that is not
sha256:<64 lowercase hex>, or commit labels that differ from each other or from
--sha. Each digest is the hash of the bytes the registry served, and each label
is read from the config blob those bytes describe. A refusal writes no values
file.

With --bd the command also reads the bd gateway image at the same tag and
records its digest under the bd key. That image must carry --sha as its commit
label; a missing tag or another commit is a refusal. Without --bd the values
file has no bd key and is written as it always was.

The viewer credential goes over https. It goes over http only to a loopback
address or to the town's own Forgejo at forgejo:3000, which has no https
endpoint inside the town network; a read from any other host over http is
refused before a request is made.

A tag that names an image index is resolved to its linux/arm64 child: the
values file records the index's own digest, the digest the cluster pulls, and
the commit label is read from that child's config. An index with no such child,
or with two, is refused.

A second run for the same commit with the same digests changes nothing. A
recorded commit whose tag now answers another digest is refused, because an
image rebuilt under the same tag is a finding, not a silent replace.

Without --out the values file goes where its readers look for it: under the
town's gastown directory, at imagevalues.DefaultRelPath. --out writes the file
where it names instead.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runUpdateImages(cmd, seams, sha, out, withBd)
		},
	}
	c.Flags().StringVar(&sha, "sha", "", "The full green commit both images carry")
	c.Flags().StringVar(&out, "out", "", "The values file to write; default is the shared path under the town's gastown directory")
	c.Flags().BoolVar(&withBd, "bd", false, "Also record the bd gateway image built for --sha under the bd key")
	c.AddCommand(newUpdateImagesPruneCmd(seams))
	return c
}

// runUpdateImages derives the pair for sha and records it once it is known
// good. withBd also derives the bd gateway image's digest under the bd key.
func runUpdateImages(cmd *cobra.Command, seams updateImagesSeams, sha, out string, withBd bool) error {
	if !imagevalues.ValidCommit(sha) {
		return fmt.Errorf("gt update images: --sha %q is not a full 40-character lowercase commit", sha)
	}
	if cmd.Flags().Changed("out") && out == "" {
		return errors.New("gt update images: --out names no values file")
	}
	if !cmd.Flags().Changed("out") {
		// The default is the file the readers look for: the shared path under
		// the town's gastown directory, never the directory the command runs in.
		if err := validateUpdateImagesSeams(seams); err != nil {
			return err
		}
		townRoot, err := seams.FindTownRoot()
		if err != nil {
			return fmt.Errorf("gt update images: finding the town root: %w", err)
		}
		out = imagevalues.PathIn(filepath.Join(townRoot, "gastown"))
	}
	next, err := deriveUpdateImagesPair(cmd.Context(), seams, sha, withBd)
	if err != nil {
		return err
	}
	return writeUpdateImagesValues(cmd, seams, out, next)
}

// deriveUpdateImagesPair reads the daemon and polecat images at sha's tag from
// the town's registry, holds their commit labels to sha, and answers the pair
// they name. withBd also reads the bd gateway image and answers its digest under
// Bd. It writes nothing: the caller decides where the pair goes. The install
// calls it too, so it refuses unwired seams itself. sha must be a full commit
// (imagevalues.ValidCommit): its tag is sliced from it.
func deriveUpdateImagesPair(ctx context.Context, seams updateImagesSeams, sha string, withBd bool) (imagevalues.Values, error) {
	if !imagevalues.ValidCommit(sha) {
		return imagevalues.Values{}, fmt.Errorf("gt update images: --sha %q is not a full 40-character lowercase commit", sha)
	}
	if err := validateUpdateImagesSeams(seams); err != nil {
		return imagevalues.Values{}, err
	}
	townRoot, err := seams.FindTownRoot()
	if err != nil {
		return imagevalues.Values{}, fmt.Errorf("gt update images: finding the town root: %w", err)
	}
	registry, err := seams.Registry(townRoot)
	if err != nil {
		return imagevalues.Values{}, fmt.Errorf("gt update images: %w", err)
	}
	if err := registry.Validate(); err != nil {
		return imagevalues.Values{}, fmt.Errorf("gt update images: %w", err)
	}
	user, token, err := seams.Credentials()
	if err != nil {
		return imagevalues.Values{}, fmt.Errorf("gt update images: reading the viewer credential: %w", err)
	}
	reader := registryReader{
		base:          registry.BaseURL(),
		registry:      registry,
		plaintextHost: plaintextHostOf(registry),
		http:          seams.HTTPClient,
		user:          user,
		token:         token,
	}
	tag := sha[:updateImagesTagLength]
	daemon, err := reader.image(ctx, "daemon", imagevalues.DaemonImage, tag)
	if err != nil {
		return imagevalues.Values{}, fmt.Errorf("gt update images: %w", err)
	}
	polecat, err := reader.image(ctx, "polecat", imagevalues.PolecatImage, tag)
	if err != nil {
		return imagevalues.Values{}, fmt.Errorf("gt update images: %w", err)
	}
	if daemon.Commit != polecat.Commit {
		return imagevalues.Values{}, fmt.Errorf("gt update images: the daemon image %s carries commit %q, the polecat image %s carries commit %q; they must be one commit",
			daemon.Repo, daemon.Commit, polecat.Repo, polecat.Commit)
	}
	if daemon.Commit != sha {
		return imagevalues.Values{}, fmt.Errorf("gt update images: the daemon image %s carries commit %q, not the requested %s", daemon.Repo, daemon.Commit, sha)
	}
	next := imagevalues.Values{
		Daemon:  registry.Ref(imagevalues.DaemonImage, daemon.Digest),
		Polecat: registry.Ref(imagevalues.PolecatImage, polecat.Digest),
		Commit:  sha,
	}
	if withBd {
		bd, err := reader.image(ctx, "bd", imagevalues.BdImage, tag)
		if err != nil {
			return imagevalues.Values{}, fmt.Errorf("gt update images: %w", err)
		}
		if bd.Commit != sha {
			return imagevalues.Values{}, fmt.Errorf("gt update images: the bd image %s carries commit %q, not the requested %s; the bd image was not built for this commit", bd.Repo, bd.Commit, sha)
		}
		next.Bd = registry.Ref(imagevalues.BdImage, bd.Digest)
	}
	return next, nil
}

// plaintextHostOf is the one non-loopback host the viewer credential may reach
// over http for r. The rule lives in forgejo, where the daemon's pair check
// shares it.
func plaintextHostOf(r imagevalues.Registry) string {
	return forgejo.PlaintextHostOf(r.Scheme, r.Host)
}

// refuseToReplaceARecordedPair answers nil when the file is absent, records
// another commit, or records this commit's daemon and polecat without a bd key
// that this run adds (so the caller writes). It answers errNoValueWrite when
// the file already holds what this run would write, or when this run names no
// bd image and the file keeps the one it has (so the caller writes nothing). It
// answers an error for a file that cannot be read, a malformed file, or a
// rebuilt image under the same tag, the bd digest included.
func refuseToReplaceARecordedPair(path string, next imagevalues.Values) error {
	existing, err := imagevalues.Load(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("gt update images: reading %s: %w", path, err)
	}
	if existing.Commit != next.Commit {
		return nil
	}
	if existing.Daemon == next.Daemon && existing.Polecat == next.Polecat {
		switch {
		case next.Bd == "" || existing.Bd == next.Bd:
			return errNoValueWrite
		case existing.Bd == "":
			return nil
		}
		return fmt.Errorf("gt update images: %s records bd %s for commit %s, but the registry now answers %s; an image rebuilt under the same tag is a finding, not a silent replace",
			path, existing.Bd, next.Commit, next.Bd)
	}
	return fmt.Errorf("gt update images: %s records daemon %s and polecat %s for commit %s, but the registry now answers %s and %s; an image rebuilt under the same tag is a finding, not a silent replace",
		path, existing.Daemon, existing.Polecat, next.Commit, next.Daemon, next.Polecat)
}

// errNoValueWrite says the values file already holds the pair, so the caller
// leaves it alone instead of rewriting it.
var errNoValueWrite = errors.New("the values file already holds the pair")

// writeUpdateImagesValues records the pair unless the file already holds it.
func writeUpdateImagesValues(cmd *cobra.Command, seams updateImagesSeams, path string, v imagevalues.Values) error {
	if err := refuseToReplaceARecordedPair(path, v); err != nil {
		if errors.Is(err, errNoValueWrite) {
			fmt.Fprintf(cmd.OutOrStdout(), "%s already records %s; nothing changed\n", path, v.Commit)
			return nil
		}
		return err
	}
	if err := seams.WriteValues(path, v); err != nil {
		return fmt.Errorf("gt update images: writing %s: %w", path, err)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "wrote %s for %s\n", path, v.Commit)
	return nil
}

// validateUpdateImagesSeams refuses a command that would report a read it
// never made.
func validateUpdateImagesSeams(s updateImagesSeams) error {
	switch {
	case s.FindTownRoot == nil:
		return errors.New("gt update images: no town lookup is wired")
	case s.Registry == nil:
		return errors.New("gt update images: no registry is wired")
	case s.Credentials == nil:
		return errors.New("gt update images: no credential reader is wired")
	case s.HTTPClient == nil:
		return errors.New("gt update images: no HTTP client is wired")
	case s.WriteValues == nil:
		return errors.New("gt update images: no values writer is wired")
	}
	return nil
}

// imageRead is one image as the registry answers it.
type imageRead struct {
	Repo   string
	Digest string
	Commit string
}

// registryReader reads manifests and config blobs from the registry's v2 API.
type registryReader struct {
	base     string
	registry imagevalues.Registry
	// plaintextHost is the one non-loopback host the credential may reach over
	// http; empty means https only.
	plaintextHost string
	http          *http.Client
	user          string
	token         string
}

// registryManifest is the part of a manifest body the reader reads. It holds
// one shape for an image manifest and for an index, so an index is recognized
// and refused rather than read as an image with no config.
type registryManifest struct {
	MediaType string `json:"mediaType"`
	Config    struct {
		Digest string `json:"digest"`
	} `json:"config"`
	Manifests []json.RawMessage `json:"manifests"`
}

// isIndex reports whether the body describes an index.
func (m registryManifest) isIndex() bool {
	switch m.MediaType {
	case "application/vnd.oci.image.index.v1+json", "application/vnd.docker.distribution.manifest.list.v2+json":
		return true
	}
	return len(m.Manifests) > 0
}

// registryConfig is the part of a config blob the reader reads.
type registryConfig struct {
	Config struct {
		Labels map[string]string `json:"Labels"`
	} `json:"config"`
}

// errRegistryNotFound is the registry's 404: no such repository, tag or blob.
var errRegistryNotFound = errors.New("the registry answered HTTP 404")

// image reads name's digest and commit label at tag, naming the image in every
// refusal. Both digests are checked against the bytes they describe, so a
// registry that answers something other than the pinned content is refused
// rather than recorded.
func (r registryReader) image(ctx context.Context, kind, name, tag string) (imageRead, error) {
	repo := r.registry.Repo(name)
	manifestURL := r.endpoint("/v2/" + r.registry.Owner + "/" + name + "/manifests/" + tag)
	var manifest registryManifest
	header, manifestBody, err := r.getJSON(ctx, manifestURL, updateImagesMaxManifest, &manifest)
	if errors.Is(err, errRegistryNotFound) {
		return imageRead{}, fmt.Errorf("the %s image %s has no tag %s in the registry", kind, repo, tag)
	}
	if err != nil {
		return imageRead{}, fmt.Errorf("reading the %s image %s: %w", kind, repo, err)
	}
	digest := header.Get("Docker-Content-Digest")
	if !imagevalues.ValidDigest(digest) {
		return imageRead{}, fmt.Errorf("the %s image %s answered digest %q, not sha256:<64 lowercase hex>", kind, repo, digest)
	}
	if got := sha256Digest(manifestBody); got != digest {
		return imageRead{}, fmt.Errorf("the %s image %s answered digest %s, but its manifest bytes hash to %s", kind, repo, digest, got)
	}
	if manifest.isIndex() {
		// The index's own digest is the one the cluster pulls, so it stays the
		// recorded digest; the commit label comes from the platform child.
		child, err := diskregistry.ChildForPlatform(tag, manifestBody, updateImagesOS, updateImagesArch)
		if err != nil {
			return imageRead{}, fmt.Errorf("the %s image %s: %w", kind, repo, err)
		}
		manifest, err = r.indexChild(ctx, kind, name, repo, child)
		if err != nil {
			return imageRead{}, err
		}
	}
	if !imagevalues.ValidDigest(manifest.Config.Digest) {
		return imageRead{}, fmt.Errorf("the %s image %s names config digest %q, not sha256:<64 lowercase hex>", kind, repo, manifest.Config.Digest)
	}
	configURL := r.endpoint("/v2/" + r.registry.Owner + "/" + name + "/blobs/" + manifest.Config.Digest)
	var config registryConfig
	_, configBody, err := r.getJSON(ctx, configURL, updateImagesMaxConfig, &config)
	if err != nil {
		return imageRead{}, fmt.Errorf("reading the %s image %s config: %w", kind, repo, err)
	}
	if got := sha256Digest(configBody); got != manifest.Config.Digest {
		return imageRead{}, fmt.Errorf("the %s image %s names config digest %s, but its config bytes hash to %s", kind, repo, manifest.Config.Digest, got)
	}
	return imageRead{
		Repo:   repo,
		Digest: digest,
		Commit: config.Config.Labels[imagevalues.CommitLabel],
	}, nil
}

// indexChild reads the platform image an index names at digest. Its bytes must
// hash to that digest, and a child that is itself an index is refused, so the
// config the label is read from is the one the index's platform entry pins.
func (r registryReader) indexChild(ctx context.Context, kind, name, repo, digest string) (registryManifest, error) {
	childURL := r.endpoint("/v2/" + r.registry.Owner + "/" + name + "/manifests/" + digest)
	var child registryManifest
	_, childBody, err := r.getJSON(ctx, childURL, updateImagesMaxManifest, &child)
	if errors.Is(err, errRegistryNotFound) {
		return registryManifest{}, fmt.Errorf("the %s image %s has no child manifest %s in the registry", kind, repo, digest)
	}
	if err != nil {
		return registryManifest{}, fmt.Errorf("reading the %s image %s child %s: %w", kind, repo, digest, err)
	}
	if got := sha256Digest(childBody); got != digest {
		return registryManifest{}, fmt.Errorf("the %s image %s child %s has manifest bytes that hash to %s", kind, repo, digest, got)
	}
	if child.isIndex() {
		return registryManifest{}, fmt.Errorf("the %s image %s child %s is an index, not an image", kind, repo, digest)
	}
	return child, nil
}

// digestAt checks that name's image is in the registry at digest: the manifest
// the registry serves under that digest hashes to it, and the registry names
// the same digest. A digest the registry does not hold is an error naming the
// image, so a rollback can refuse a pair the registry no longer carries.
func (r registryReader) digestAt(ctx context.Context, kind, name, digest string) error {
	repo := r.registry.Repo(name)
	if !imagevalues.ValidDigest(digest) {
		return fmt.Errorf("the %s image %s names digest %q, not sha256:<64 lowercase hex>", kind, repo, digest)
	}
	manifestURL := r.endpoint("/v2/" + r.registry.Owner + "/" + name + "/manifests/" + digest)
	var manifest registryManifest
	header, manifestBody, err := r.getJSON(ctx, manifestURL, updateImagesMaxManifest, &manifest)
	if errors.Is(err, errRegistryNotFound) {
		return fmt.Errorf("the %s image %s has no digest %s in the registry", kind, repo, digest)
	}
	if err != nil {
		return fmt.Errorf("reading the %s image %s at %s: %w", kind, repo, digest, err)
	}
	if answered := header.Get("Docker-Content-Digest"); answered != digest {
		return fmt.Errorf("the %s image %s answered digest %q for %s", kind, repo, answered, digest)
	}
	if got := sha256Digest(manifestBody); got != digest {
		return fmt.Errorf("the %s image %s at %s has manifest bytes that hash to %s", kind, repo, digest, got)
	}
	return nil
}

// endpoint is one v2 API path under the reader's base URL.
func (r registryReader) endpoint(path string) string {
	return strings.TrimRight(r.base, "/") + path
}

// sha256Digest is the digest of body, the form a registry reports.
func sha256Digest(body []byte) string {
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// getJSON sends one GET with the viewer's basic credential and decodes a JSON
// body into out, bounded by updateImagesTimeout and limit bytes. It returns the
// response header and the raw body, because the caller hashes the body to check
// the digest the registry reported against it.
func (r registryReader) getJSON(ctx context.Context, rawURL string, limit int64, out any) (http.Header, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, updateImagesTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("the registry URL is not a URL: %w", err)
	}
	if err := checkCredentialTransport(req.URL, r.plaintextHost); err != nil {
		return nil, nil, err
	}
	req.Header.Set("Accept", updateImagesAccept)
	req.SetBasicAuth(r.user, r.token)
	resp, err := r.client().Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, nil, errRegistryNotFound
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return nil, nil, fmt.Errorf("the registry answered HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, nil, fmt.Errorf("reading the registry's answer: %w", err)
	}
	if int64(len(body)) > limit {
		return nil, nil, fmt.Errorf("the registry's answer is larger than %d bytes", limit)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return nil, nil, fmt.Errorf("the registry's answer does not parse: %w", err)
	}
	return resp.Header, body, nil
}

// client is the wired client with the redirect rule: a redirect that changes
// the scheme or the host is refused, so the credential attached to the first
// request never follows a Location to another endpoint.
func (r registryReader) client() *http.Client {
	c := *r.http
	c.CheckRedirect = imagevalues.SameEndpointRedirect
	return &c
}

// checkCredentialTransport refuses an http URL the viewer credential may not
// reach. The check lives in imagevalues, shared with the daemon's pair check;
// plaintextHost is the town's own Forgejo, from forgejo.PlaintextHostOf.
func checkCredentialTransport(u *url.URL, plaintextHost string) error {
	return imagevalues.CheckCredentialTransport(u, plaintextHost)
}
