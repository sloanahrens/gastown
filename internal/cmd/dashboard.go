package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/shlex"
	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/cloudledger"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/deepseekspend"
	"github.com/steveyegge/gastown/internal/doltserver"
	"github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/jev/dispatch"
	"github.com/steveyegge/gastown/internal/jev/health"
	"github.com/steveyegge/gastown/internal/jev/scorecard"
	"github.com/steveyegge/gastown/internal/jev/scrub"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/procutil"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/townhealth"
	"github.com/steveyegge/gastown/internal/townstatus"
	"github.com/steveyegge/gastown/internal/workspace"
)

var (
	dashboardPort                 int
	dashboardBind                 string
	dashboardSince                string
	dashboardSpendCmd             string
	dashboardJevSpendCmd          string
	dashboardJevUSDPerBillion     float64
	dashboardForgejoRepos         []string
	dashboardClaudePlanUSD        float64
	dashboardClaudePlanRenewalDay int
	dashboardMangoDir             string
	dashboardOpen                 bool
)

var dashboardCmd = &cobra.Command{
	Use:     "dashboard",
	GroupID: GroupDiag,
	Short:   "Serve a read-only localhost page that shows what gt tail -f shows",
	Long: `Serve one page on localhost that shows the town the way gt tail -f does:
the health verdict, the queue waiting to land, the polecat seats and what they
hold, the machine's load and what burns it, the cloud patrol's latest report
when this machine runs one, the overseer's own hourly report, the questions the
overseer has filed for the operator, the DeepSeek spend, the recent activity
of the Forgejo repos the viewer can see, and the same default-view feed gt tail
prints.

It reads what gt tail reads — the events journals, the landings files, the
daemon log, the watch feed, the daemon's health report — through the same
sources and the same filter. It forks no bd, tmux, gh or git child per page.
One hub polls on its own clock and pushes to every open page, and when no page
is open it polls nothing.

The page is read-only. It binds loopback only and refuses any request whose
Host is not a loopback name.

--spend-cmd names a command that prints the DeepSeek spend report as JSON. When
it is empty, the dashboard reads the town's deepseek_balance cost samples (the
rows the balance patrol writes) on every poll, and answers from
~/.claude/tools/deepseek-spend.py --json, or from the report built in process
from the balance ledger in ~/.claude/docs/research/deepseek-spend, only while
the town has no usable row (in the cluster the ledger is the file source). The
log names the source that answered each time it changes. The rows carry the
balance of the newest sample the balance patrol wrote, and the ledger report the
balance of its newest row; neither is a live read, and only the tool asks for
one.
The command runs every five minutes while a page is open; with no rows and
neither file, the spend panel is left out. Each report read also rewrites the
town's watch reading, <town>/.runtime/watch/spend.json, as {ts, per_hour,
balance} — what the hourly snapshot, gt tail and gt report read as the live
DeepSeek rate — with ts the instant the balance is from: the newest row's own
when the rows answer, and the newest ledger sample's for a file report, so a
patrol or ledger that stopped shows the reading's age rather than the poll's. A
report that carries no balance or no instant of its own leaves the file as it
was, and a file that cannot be rewritten is marked on the Reads pane and leaves
the panel drawing the report it read.

--jev-spend-cmd names the command that prints the Jev ledger's spend as JSON
(default: gt jev spend --json --hours 24). The command is split like a shell
line, so quote a path that holds a space. The ledger stores tokens and never
dollars, so --jev-usd-per-billion-tokens (default 42) prices them: it is
appended to the command as --usd-per-billion-tokens unless the command already
names one. The command runs every five minutes while a page is open and draws the Jev row of the Cost panel
beside the DeepSeek and Claude lines: the calls and dollars over the command's
--hours window, and the caller that cost the most. A command that fails or
prints anything else shows the row as unavailable and leaves the other spend
lines alone; an empty value leaves the row out.

The JEV panel reads the scorecard cache that
gt jev scorecard --refresh writes (<town>/.runtime/jev/scorecard.json) every
minute while a page is open and starts no process for it. It draws one line per
battery: its items logged, how many of them are labeled, how many the report
skipped as unanswered, and each question's verdict (earning, not-yet or
no-signal), such as finding 212/140 fix_worthy:earning any_duplicate:not-yet,
and how long ago that battery's score was computed. A battery with no log in
the window shows -. The test-selection battery counts packages rather than
items: its line says packages and the title line leaves it out, so its packages
cannot swamp a headline about items. A battery whose refresh failed draws the
last good block the cache kept and says so; one with no block to keep shows
unavailable and the title names it. A missing cache reads "no scorecard yet: run
gt jev scorecard --refresh". A cache that cannot be read shows the scorecard
unavailable and keeps the last good panel. The Cost panel's spend row is left
alone.

--claude-plan-usd prices the plan meter beside it: the Claude weekly and
five-hour limits, read every minute from the town's claude_plan cost samples
(the rows gt usage sample records), and from the samples file the status line
appends to .runtime/claude-plan/samples.jsonl only while the town has no such
row, with the pace, the projection to the reset and the week's dollars drawn
against that monthly price. The log names the source that answered each time it
changes. The same read rolls the weeks up into the billing month that starts on
the plan's renewal day (--claude-plan-renewal-day, the 18th by default): each
week is recorded once, as its reset passes, in .runtime/claude-plan/weeks.jsonl,
and the month reports what those weeks came to against the plan's price, how
many ran to 90% of the limit and how it compares with the month before. The
samples file is trimmed to ninety days while it is the source; the weekly
history is what outlives it.

The same samples draw a Claude series in the Cost panel's daily and hourly
charts, in the same buckets as the DeepSeek bars: each rise in the weekly
percentage is worth its share of the week at that price, the drop across a
weekly reset is not spend, a bucket with no sample is hatched rather than drawn
as zero, and a rise that spans such a bucket is priced nowhere. The series is
labeled a plan-equivalent estimate.

The Forgejo panel reads the viewer role's token file
(~/.config/gt/forgejo-viewer.env) and lists the recent activity of every rig
cut over to Forgejo, every three minutes, GET only: the rigs whose
merge_queue.forgejo block names a remote, or the repos the token can see when
no rig has one. A rig repo the viewer's token cannot read is named in the panel
rather than left out, so a missing rig never reads as a quiet one.
--forgejo-repo owner/name reads exactly the repos named instead, and may be
repeated. With no token file the panel is left out, and a refresh that fails
shows the last good feed marked stale.

The News pane above the Machine panel lists the current top five Hacker News
stories, one line each, with the story's points, comments and domain in the
line's hover. The hub reads them from the public Hacker News API and holds what
it read for five minutes, so the page never calls Hacker News itself. A refresh
that fails keeps the last good five dimmed under a "stale" note; before any
success the pane says it is unavailable. Neither raises an alert or moves the
health pill.

The Deploys block under the Cloud panel's findings reads those same repos'
deploy.yml and staging.yml runs — every run of either workflow, whatever its
event — with a landing's staging run tagged as one, each run's stages in the
order their needs give, refreshed every minute. It infers runner trouble from
the run itself: the runners API is owner-only and answers the viewer 403, so a
run nothing has picked up, and one that has not moved, are said as inferences.

The block's scheduled rows are the apps' hourly health.yml checks (dv-4qtt),
folded rather than listed: one row per app and environment — staging and prod —
with the newest result, the last green and the pass count over the newest 24
runs, the runs the reader could not read counted beside it. A check skipped
because the app is off reads "off on purpose" and is never green, and the header
carries a red marker naming every repo whose newest check failed, or a degraded
one naming a repo whose newest check nobody has a reading of. A repo with no
health.yml run shows nothing extra.

The Cloud panel reads the report the cloud patrol writes — report.json with a
heartbeat beside it — from /Users/Shared/gt-cloud/reports, or from the
directory GT_CLOUD_REPORTS_DIR names. It shows when the patrol last ran,
whether that is overdue, the projects it watches and its open findings by
severity, and it writes nothing there. On a machine with no reports directory
the panel says so and is re-read at a slow interval rather than every minute.

The overseer's two readings that go stale ride the top strip: "overseer" says
alive, a silent window, no heartbeat or unavailable, judged against
overseer.silent_after (amber unless alive), and "dispatcher last tick" says how
long ago the spec dispatcher last ticked, amber past 150 seconds and red past
300, with "not ticking" beside the age once it is red. The state still carries
the heartbeat and journal (overseer) and the dispatcher's last tick and skipped
beads (dispatch) on /api/state. gt overseer beat and gt overseer log write
the heartbeat and journal.

The Reports panel lists the daily reports the town's birds leave, closed by
default, and links each bird's daily page, its page from the day before and
its topic pages. /api/birds answers the rows from the runtime directory each
bird writes under, and /birds/<bird>/<file> serves one bird's page from that
directory. The dashboard reads those files and writes nothing.

The Attention panel is the one list of what waits on a decision or an action:
the town's open escalation beads, the open overseer questions and the attention
queue's standing wake events, each row tagged with the owner who has to move and
filtered by that tag. A question's row carries its question, the answer the
overseer recommends, the work it holds up, how long it has waited and the bead
id to answer — the operator answers with gt answer, which comments on the
bead. The page draws it and never writes: there is no form, and a question is
closed from a terminal.

Lifecycle: the dashboard watches its own binary and the town registry. When make
install replaces the binary, or a rig is added to or removed from the town, the
dashboard restarts itself in place: same PID, same flags, same listening socket,
so the port never closes. The pollers are stopped first and the bd and git
reads in flight, queue row expansions included, are waited for (killed after 10
seconds), so the restart leaves no defunct child; a row expanded during the
restart gets a retryable error. Open pages reconnect and reload. If the new binary
fails to run or the restart fails, the running build keeps serving and says so.
--open fires on the first launch only. Not available on Windows.

Examples:
  gt dashboard                 # http://127.0.0.1:8787
  gt dashboard --port 9000 --open`,
	Args: cobra.NoArgs,
	RunE: runDashboard,
}

func init() {
	dashboardCmd.Flags().IntVar(&dashboardPort, "port", 8787, "Port to listen on")
	dashboardCmd.Flags().StringVar(&dashboardBind, "bind", "127.0.0.1", "Address to bind; loopback only")
	dashboardCmd.Flags().StringVar(&dashboardSince, "since", "2h", "How far back the feed starts (as gt tail --since)")
	dashboardCmd.Flags().StringVar(&dashboardSpendCmd, "spend-cmd", "", "Command that prints the DeepSeek spend report as JSON (default: the town's deepseek_balance rows, else the ~/.claude tool outside the cluster, else the report built from the balance ledger)")
	dashboardCmd.Flags().StringVar(&dashboardJevSpendCmd, "jev-spend-cmd", defaultJevSpendCmd, "Command that prints the Jev ledger's spend as JSON; empty leaves the Jev row out")
	dashboardCmd.Flags().Float64Var(&dashboardJevUSDPerBillion, "jev-usd-per-billion-tokens", defaultJevUSDPerBillionTokens, "Price of Jev's tokens in US dollars per billion, passed to the --jev-spend-cmd command")
	dashboardCmd.Flags().StringArrayVar(&dashboardForgejoRepos, "forgejo-repo", nil, "Repo (owner/name) the Forgejo panel reads; repeatable (default: every rig cut over to Forgejo)")
	dashboardCmd.Flags().BoolVar(&dashboardOpen, "open", false, "Open the page in the default browser")
	dashboardCmd.Flags().Float64Var(&dashboardClaudePlanUSD, "claude-plan-usd", dashboard.ClaudePlanDefaultUSD, "Monthly price of the Claude plan the plan meter's percentages are drawn against")
	dashboardCmd.Flags().IntVar(&dashboardClaudePlanRenewalDay, "claude-plan-renewal-day", dashboard.ClaudePlanDefaultRenewalDay, "Day of the month the Claude plan renews on; the plan meter's month rollup runs from this day to the next")
	dashboardCmd.Flags().StringVar(&dashboardMangoDir, "mango-dir", "", "Directory the town-metrics panel.json is read from (default <town>/.runtime/metrics/latest)")
	rootCmd.AddCommand(dashboardCmd)
}

func runDashboard(cmd *cobra.Command, _ []string) error {
	addr := net.JoinHostPort(dashboardBind, fmt.Sprint(dashboardPort))
	if !dashboard.IsLoopbackAddr(addr) {
		return fmt.Errorf("--bind %s: the dashboard binds loopback only", dashboardBind)
	}
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return err
	}
	loc := time.Local
	cutoff, err := parseTailSince(dashboardSince, time.Now(), loc)
	if err != nil {
		return err
	}
	jevArgv, err := jevSpendArgv(dashboardJevSpendCmd, dashboardJevUSDPerBillion)
	if err != nil {
		return err
	}
	hub, closeSources, err := newDashboardHub(townRoot, cutoff, loc, dashboardSpendCmd, jevArgv, dashboardClaudePlanUSD, dashboardClaudePlanRenewalDay, dashboardMangoDir, cmd.OutOrStdout())
	if err != nil {
		return err
	}
	// The feed's journal connections are held for the server's lifetime, and
	// handed back when it ends with it (gt-jw9sr).
	defer closeSources()
	ln, inherited, err := dashboardListener(addr, os.Getenv(dashboardListenFDEnv))
	if err != nil {
		return err
	}
	if inherited {
		// A child the replaced image stranded (a poll hung past the kill bound)
		// is ours now and defunct; no Wait will ever claim it. Reap it before
		// the hub starts any child of its own.
		if n := procutil.ReapZombieChildren(); n > 0 {
			dashboardLogf(cmd.OutOrStdout())("reaped %d defunct child(ren) inherited from the previous image", n)
		}
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	run := procutil.StartStoppable(ctx, hub.Run)

	// A new gt binary on disk (make install) or a rig added to the town
	// restarts the dashboard in place; see the lifecycle note in the command
	// help.
	if exe, err := os.Executable(); err == nil && dashboardCanReexec {
		go superviseRestart(ctx, exe, dashboardRegistryPath(townRoot), ln, run, cmd.OutOrStdout())
	}

	srv := &http.Server{Handler: hub.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	url := "http://" + addr
	fmt.Fprintf(cmd.OutOrStdout(), "gt dashboard: %s (read-only, loopback only; polls only while a page is open)\n", url)
	if dashboardOpen && !inherited { // a restart is not a second launch
		_, _ = procutil.Start("open", url) // procutil waits on the child, so it leaves no zombie
	}
	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

// dashboardRegistryPath is the town registry file a restart follows. The rig
// registry is the machine config file's "registry" section (config layout.go),
// and gt rig add rewrites that file to add or remove a rig.
func dashboardRegistryPath(townRoot string) string {
	return filepath.Join(townRoot, filepath.FromSlash(config.MachineConfigFile))
}

// dashboardRuntimeDir is the town's runtime directory: the birds each write a
// directory here holding their daily reports, beside the town's other runtime
// state. The dashboard only reads it.
func dashboardRuntimeDir(townRoot string) string {
	return filepath.Join(townRoot, ".runtime")
}

// dashboardKeptEvents returns the reader that puts the alerts the town's
// dashboard events file holds into the hub as it starts, so the EVENTS feed
// opens with what the daemon kept instead of watching it arrive as news. The
// daemon writes the file; the dashboard reads it and writes nothing.
func dashboardKeptEvents(townRoot string) func() ([]dashboard.Alert, error) {
	path := filepath.Join(dashboardRuntimeDir(townRoot), "dashboard-events.jsonl")
	return func() ([]dashboard.Alert, error) {
		return dashboard.ReadEvents(path)
	}
}

// dashboardCloudChecksPath is where the devops rig's cloud-check plugin writes
// its status inside the town: one JSON file per run, overwritten each time.
func dashboardCloudChecksPath(townRoot string) string {
	return filepath.Join(townRoot, ".runtime", "cloud-check", "status.json")
}

// dashboardMangoPath is the directory the town-metrics panel is read from: the
// --mango-dir value when it is set, else the metrics writer's latest directory
// inside the town.
func dashboardMangoPath(townRoot, mangoDir string) string {
	if mangoDir != "" {
		return mangoDir
	}
	return filepath.Join(townRoot, ".runtime", "metrics", "latest")
}

// closeCloudLedger releases the cloud step's database pool when the source holds
// one. The hub is stopping, so a close error is reported on stderr, the one
// place left to report it.
func closeCloudLedger(s cloudledger.Source) {
	if c, ok := s.(io.Closer); ok {
		if err := c.Close(); err != nil {
			fmt.Fprintf(os.Stderr, "dashboard: closing the cloud ledger: %v\n", err)
		}
	}
}

// dashboardTailOptions selects the feed's sources: the landings, the daemon log
// and the watch feed, and the gateway's call log when gateway is set. The feed
// reads no store's bd events journal (gt-ug7zed). deploys is passed through as
// the caller set it: with a tracker, the daemon source is wrapped in that
// tracker.
func dashboardTailOptions(townRoot string, cutoff time.Time, loc *time.Location, rigNames func(townRoot string) ([]string, error), beads *tailBeads, deploys *tailDeploys, gateway tailGatewayReader) tailOptions {
	kinds := map[string]bool{tailKindLandings: true, tailKindDaemon: true, tailKindWatch: true}
	if gateway != nil {
		kinds[tailKindGateway] = true
	}
	return tailOptions{
		townRoot: townRoot,
		kinds:    kinds,
		cutoff:   cutoff, loc: loc, now: time.Now,
		rigNames: rigNames, beads: beads, deploys: deploys,
		gateway: gateway,
	}
}

// dashboardTailSources is the feed's source list: buildTailSources's, with the
// watch source reduced to the attention transitions alone, leaving out the
// monitors' stale alerts file, which gt tail keeps (gt-d9djvn).
func dashboardTailSources(o tailOptions) ([]tailSource, []tailLine, error) {
	sources, preface, err := buildTailSources(o)
	if err != nil {
		return nil, nil, err
	}
	for i, s := range sources {
		if _, ok := s.(*tailWatchSource); ok {
			sources[i] = newTailWatchAttentionSource(o.townRoot, o.cutoff, o.now)
		}
	}
	return sources, preface, nil
}

// dashboardGatewayReader is the feed's gateway reader: the pusher the daemon
// sends the workspace with, built from the URL and token settings the doctor
// reads. It is nil when either is unset, so the feed leaves the source out.
func dashboardGatewayReader(getenv func(string) string) tailGatewayReader {
	pusher := bdGatewayPusherFromEnv(getenv)
	if pusher.URL == "" || pusher.TokenFile == "" {
		return nil
	}
	return pusher
}

// dashboardHubSeam lets a test drive the hub's feed without the environment:
// gateway stands in for the reader dashboardGatewayReader(os.Getenv) builds when
// it is set, observe receives the options the feed's sources are built from,
// backoffRead stands in for the backoff reader, and observeTrend receives the
// Trend closure. The command passes no seam, so production reads the
// environment and observes nothing.
type dashboardHubSeam struct {
	gateway      tailGatewayReader
	observe      func(tailOptions)
	backoffRead  backoffReader
	observeTrend func(func() *dashboard.Trend)
}

// newDashboardHub wires a hub to the readers gt tail -f uses. The returned
// function releases the connections the feed holds open; the caller runs it
// when the server stops. A test passes at most one seam to give the hub's feed
// a gateway reader and to see the options it builds (gt-5jz9bs); the command
// passes none.
func newDashboardHub(townRoot string, cutoff time.Time, loc *time.Location, spendCmd string, jevSpendArgv []string, claudePlanUSD float64, claudePlanRenewalDay int, mangoDir string, out io.Writer, seams ...dashboardHubSeam) (*dashboard.Hub, func(), error) {
	// The cloud step's source comes from these settings, so a file that does
	// not parse stops the hub here rather than showing a pane read from a step
	// the town meant to configure differently.
	townSettings, err := config.LoadTownSettings(config.TownSettingsPath(townRoot))
	if err != nil {
		return nil, nil, fmt.Errorf("dashboard: reading town settings: %w", err)
	}
	beadReads := openDashboardBeads(townRoot)
	rigOfBead := landingRig(townRoot)
	// Who submitted a bead, for a landing on the operator's reserved ops branch:
	// gt done records it as the author of the bead's newest "Submitted for
	// landing" comment, asked of the bead reader the rows already use (gt-6ua0sn).
	submittedBy := func(rig, id string) string { return beadReads.submittedBy(rig, id) }
	// The deploy block reads the same repos through the same viewer client as
	// the Forgejo panel, so the two are wired together from one token read;
	// the staging ship reader dates the app rigs' landings off the same runs.
	forgejoFeed, forgejoDeploys, stagingShip, gastownPipeline := dashboardForgejoReaders(townRoot, dashboardForgejoRepos, dashboardLogf(out))
	news, err := dashboardNewsReader(townRoot)
	if err != nil {
		return nil, nil, err
	}
	whyLog := newDashWhyLog(dashboardLogf(out))
	// The dispatch clock the Age column reads and the overrun guard judges, one
	// reader for the panel's whole life so each poll reads only the log's
	// appended lines (gt-tzbtf). The deploy tracker reads it too, for a landing
	// the daemon log holds no dispatch line for (gt-04hbp5), so it is built
	// before the tracker.
	dispatches := events.NewDispatchReader(townRoot)
	deploys := dashboardDeploys(townRoot, rigOfBead, cutoff, stagingShip, whyLog, dispatches)
	var seam dashboardHubSeam
	if len(seams) > 0 {
		seam = seams[0]
	}
	gateway := seam.gateway
	if gateway == nil {
		gateway = dashboardGatewayReader(os.Getenv)
	}
	tailOpts := dashboardTailOptions(townRoot, cutoff, loc, knownRigNames, beadReads, deploys, gateway)
	if seam.observe != nil {
		seam.observe(tailOpts)
	}
	sources, preface, err := dashboardTailSources(tailOpts)
	if err != nil {
		return nil, nil, err
	}
	view := newTailView(loc, tailViewOptions{
		gitUser: tailGitUser(townRoot),
		beads:   beadReads,
	})
	pending := preface
	feed := func() []dashboard.Entry {
		batches := pollTailSources(sources)
		all := append([]tailLine(nil), pending...)
		pending = nil
		for _, b := range batches {
			all = append(all, b...)
		}
		var out []dashboard.Entry
		for _, l := range mergeTail(all) {
			if view.Show != nil {
				var ok bool
				if l, ok = view.Show(l); !ok {
					continue
				}
			}
			out = append(out, dashboardEntry(view, l))
		}
		return out
	}
	recs := newDashLandings(townRoot)
	// Who submitted a landing, for the rows whose own record names no branch:
	// read from the landing worker's submission record, never from the bead's
	// holder, which a rejection reassigns (gt-gclus). The reserved ops branch
	// reads the bead's submission comment through the same lookup (gt-6ua0sn).
	submitters := newDashSubmitters(townRoot, dashboardLogf(out)).withSubmittedBy(submittedBy)
	seatCache := newDashSeatCache()
	// Who holds a bead, read once per row: the Landings pane's live rows and
	// the om panel's running reviews both name a landing's polecat, and they
	// ask the same reader for it.
	polecatFor := func(rig, id string) string {
		if issue := beadReads.issue(rig, id); issue != nil {
			return polecatOfAssignee(issue.Assignee)
		}
		return ""
	}
	// The polecat time a queued, rejected or running Landings row draws, read
	// from the spans log through the landing worker's reader (gt-kmp7c, gt-du2p9d).
	polecatTimes := spanPolecatTimes(townRoot)
	om := newOMReader(townRoot, recs, polecatFor)
	models := newModelsReader(townRoot)
	// The operator's dispatch hold file, for the header's chip: it is a stat
	// and the file's first line, so it keeps the minute clock the other slow
	// readers use.
	hold := dashboard.NewHoldReader(townRoot)
	tierSweeps := newTierSweepReader(townRoot)
	// The gt update job's own record, for the feed's update section: the page
	// draws it beside the dispatch hold so the operator sees why nothing runs.
	// A record that cannot be read is logged, because otherwise it looks the
	// same as a town where no run has happened.
	updateStatus := newUpdateStatusReader(townRoot).withLogf(dashboardLogf(out))
	escalations := newDashEscalationReader(townRoot)
	followups := newDashFollowupReader(townRoot)
	backoff := newDashBackoff(townRoot)
	if seam.backoffRead != nil {
		backoff.read = seam.backoffRead
	}
	queue := newDashQueueReader(townRoot).withPolecatTimes(polecatTimes)
	cloudSettings := townSettings.ResolveCloud(os.Getenv)
	cloudSource := cloudledger.NewSource(cloudSettings)
	cloud := dashboard.NewCloudReaderFromSource(cloudSource).
		WithChecks(dashboard.NewCloudChecksReader(dashboardCloudChecksPath(townRoot))).
		WithApps(dashboard.NewAppPowerReaderFromSource(cloudSettings.OffDir, cloudSource))
	birds := dashboard.NewBirdReportsReader(dashboardRuntimeDir(townRoot)).WithHeadline(dashboardHeadlineBird(townRoot)).WithActivity(newBirdActivity(func(id string) (*beads.Issue, error) {
		return beadReads.show(tailTownRig, id)
	}, time.Now, whyLog.logf).Last)
	// The reasons behind a failed seats, ready or questions read are logged
	// once per change, so a read that stays down is one line (gt-6qc3nw.2).
	questions := newDashQuestionsReader(townRoot).withWhy(whyLog)
	overseerPane := newDashOverseerReader(townRoot, func() (int, error) {
		open, err := questions.list()
		return len(open), err
	})
	usage := newDashboardUsageReader(townRoot)
	claudePlan := newDashboardClaudePlanRead(townRoot, beadReads.costSamples, os.UserHomeDir, os.Stat, whyLog, usage, claudePlanUSD, claudePlanRenewalDay, time.Now)
	rework := newDashReworkReader(townRoot).withStages(om.stagesSince)
	loads := newDashLoads(townRoot, time.Now)
	mango := dashboardMangoPath(townRoot, mangoDir)
	// One reader for the panel's whole life: it reads only what Jev appended
	// since the last publish, and it is read from the shared attention package
	// so the dashboard does not reach into the battery's own (gt-b9j3o.2).
	attentionScoreReader := attention.NewScoreReader(attention.AnswersPath(townRoot))
	landingRiskReader := attention.NewLandingRiskReader(attention.LandingRiskPath(townRoot))
	spend, spendReason := resolveSpend(spendCmd, beadReads.costSamples, whyLog)
	// The System updates section joins the pipeline runs through the same
	// cadence the Deploys reader uses (Config.DeploysEvery is set from the same
	// constant), so the section's own faster poll costs no Forgejo calls.
	systemUpdatesRead := func() *dashboard.SystemUpdates {
		return systemUpdates(townRoot, tierSweeps, gastownPipeline, time.Now())
	}
	trend := func() *dashboard.Trend {
		now := time.Now()
		// One scan serves both windows: the trend buckets the last 24
		// hours, the velocity series the last 72. Asking for the wider
		// window means the series' rejected hours older than a day are
		// read, not drawn as zero because the reader stopped at a day.
		stages, rejects, logErr := om.trendInputs(velocityWindowStart(now))
		tr := buildTrendWithVelocity(now, recs.get(), stages, rejects, loads.points(), polecatTimes)
		markTrendUnread(tr, logErr)
		markLandingsUnread(tr, recs.unread())
		names := landingNames{who: submitters.get(), submitter: submittedBy}
		crew := submitters.crewLookup()
		live := runningRows(om.running(now.Add(-trendHours*time.Hour)), rigOfBead, livePolecatName(polecatFor, names.who))
		title := func(rig, id string) string { return beadReads.title(rig, id) }
		cachedTitle := func(rig, id string) (string, bool) { return beadReads.cachedTitle(id) }
		// A rejected row with no landed record takes its priority, sp:
		// estimate and agent from the bead (gt-4ppnp3).
		rejectedFields := func(keys []rejectedBeadKey) (map[rejectedBeadKey]rejectedBeadFields, error) {
			return beadReads.rejectedBeadFields(townRoot, keys)
		}
		recent := buildRecentLandings(now, recs.get(), stages, rejects, live, deploys.shipStatus, title, names, crew, polecatTimes, rigOfBead, cachedTitle, rejectedFields, recentLandingRows)
		tr.Recent = withBackoffRows(recent, backoff.get(), title, names.who)
		markBackoffUnread(tr, backoff.unread())
		tr.LandingsPaused = dashboardLandingsPause(townRoot, now)
		return tr
	}
	if seam.observeTrend != nil {
		seam.observeTrend(trend)
	}
	cfg := dashboard.Config{
		Feed: feed,
		Summary: func() dashboard.Summary {
			return dashboardSummary(townRoot, deploys, recs, seatCache, dispatches, whyLog)
		},
		Health:         func() dashboard.Health { return dashboardHealth(townRoot) },
		Machine:        dashboard.SampleMachine,
		Cloud:          func() *dashboard.Cloud { return cloud.Read(time.Now()) },
		Mango:          func() *dashboard.Mango { return dashboard.ReadMango(mango, time.Now()) },
		Disk:           func() *dashboard.Disk { return dashboard.ReadDisk(dashboardRuntimeDir(townRoot), time.Now()) },
		Spend:          spend,
		SpendReason:    spendReason,
		SpendHours:     dashboardSpendHours(),
		JevSpend:       dashboardJevSpend(jevSpendArgv),
		Jobs:           dashboardJobs(jobsArgv(), execSpend),
		JobsEvery:      jobsEvery,
		JevScorecard:   dashboardJevScorecard(townRoot),
		JevCap:         dashboardJevCap(townRoot),
		OM:             func() *dashboard.OM { return om.read(time.Now()) },
		TierSweep:      func() *dashboard.TierSweep { return tierSweeps.read(time.Now()) },
		Update:         func() *dashboard.UpdateStatus { return updateStatus.read(time.Now()) },
		SystemUpdates:  systemUpdatesRead,
		Forgejo:        forgejoFeed,
		News:           news,
		Deploys:        forgejoDeploys,
		DeploysEvery:   systemUpdatesPipelineEvery,
		Birds:          func() []dashboard.BirdReport { return birds.Read(time.Now()) },
		BirdsDir:       dashboardRuntimeDir(townRoot),
		Questions:      func() *dashboard.Questions { return questions.read(time.Now()) },
		Overseer:       func() *dashboard.Overseer { return overseerPane.read(time.Now()) },
		Usage:          func() *dashboard.Usage { return usage.read(time.Now()) },
		ClaudePlan:     claudePlan,
		Rework:         func() *dashboard.Rework { return rework.read(time.Now()) },
		Escalation:     func() *dashboard.Escalations { return escalations.read(time.Now()) },
		Followups:      func() *dashboard.FollowupFlow { return followups.read(time.Now()) },
		FollowupsEvery: 60 * time.Second,
		Dispatch:       om.dispatch,
		Attention:      dashboard.NewAttentionFollower(townRoot).Read,
		AttentionItems: dashboard.NewAttentionFollower(townRoot).Items,
		KeptEvents:     dashboardKeptEvents(townRoot),
		NeedsHuman:     attentionScoreReader.Scores,
		LandingRisk:    landingRiskReader.Risks,
		Models:         models.read,
		Hold:           func() *dashboard.Hold { return hold.Read(time.Now()) },
		SeatRoster:     func() dashboard.SeatRoster { return dashboardSeatRoster(poolLiveFor(townRoot)) },
		Queue:          func() *dashboard.Queue { return queue.read(time.Now()) },
		Bead:           queue.detail,
		// The Dolt panel's sections register from their own init; this reads
		// them every half minute, since the readings are live server state.
		Dolt:       dashboardDolt(townRoot),
		DoltEvery:  30 * time.Second,
		Trend:      trend,
		LoadSample: loads.append,
	}
	cfg = withExecutive(cfg, dashboard.NewExecutiveReader(executiveFetch(townRoot, &http.Client{}, os.ReadFile)))
	return dashboard.NewHub(cfg), func() { closeTailSources(sources); closeCloudLedger(cloudSource) }, nil
}

// dashboardDeploys builds the deploy tracker the Landings pane reads: the
// town's ship definitions, the events journal's dispatch clock for a landing
// the daemon log holds no dispatch line for, and the horizon the pane's table
// needs.
//
// The table spans a whole day of landings while the feed's own window is the
// --since it was started with. Without the horizon a row older than that
// window has no record, so its Ship cell draws a dash however it shipped
// (gt-b5hw2). why logs which repository the ancestry check reads; nil logs
// nothing. dispatches is the panel's one dispatch reader; nil leaves hand-slung
// landings undated.
func dashboardDeploys(townRoot string, rigOf func(bead string) string, cutoff time.Time, staging tailShipStaging, why *dashWhyLog, dispatches *events.DispatchReader) *tailDeploys {
	deploys := newTailDeploys(time.Now, tailGitAncestry(townRoot, why), cutoff)
	deploys.setShipDefinitions(tailRestartRig(townRoot), rigOf, staging)
	deploys.setHorizon(trendHours * time.Hour)
	if dispatches != nil {
		deploys.setSlungClock(dispatches.StartBefore, why)
	}
	return deploys
}

// dashboardEntry renders a tail line the way the stream's default view does,
// without the clock and rig columns the page draws itself.
func dashboardEntry(v tailView, l tailLine) dashboard.Entry {
	if v.Trim {
		l = tailTrimEventFields(l, v.GitUser)
	}
	if l.Title == "" && l.Verdict == "" && v.Beads != nil {
		l.Title = v.Beads.lineTitle(l)
	}
	text := tailText(l.Text)
	annotation := l.Verdict
	if annotation == "" {
		annotation = l.Title
	}
	if annotation != "" {
		text += tailAnnotationSep + tailText(annotation)
	}
	return dashboard.Entry{At: l.At, Rig: tailToken(l.Rig), Kind: l.Kind, Text: text, Class: dashboardClassName(tailLineClass(l))}
}

func dashboardClassName(c tailClass) string {
	switch c {
	case tailClassFailure:
		return "failure"
	case tailClassWarning:
		return "warning"
	case tailClassSuccess:
		return "success"
	case tailClassLanding:
		return "landing"
	case tailClassDispatch:
		return "dispatch"
	case tailClassRestart:
		return "restart"
	}
	return "plain"
}

var dashboardVerdicts = []string{"green", "degraded", "red", "unknown"}

// dashboardLandingsPause is the landing hold the Landings pane names, read from
// the health report gt status --line reads. A report that cannot be read, or
// is stale with no pause on it, is unknown rather than clear: the pane must not
// show landings running when nothing has ruled out a pause (gt-ckc93z).
func dashboardLandingsPause(townRoot string, now time.Time) *dashboard.LandingsPause {
	_, v, rep := townstatus.HealthView(townRoot, now)
	if rep == nil {
		return &dashboard.LandingsPause{Unknown: true}
	}
	if rep.LandingPaused != "" {
		return &dashboard.LandingsPause{Reason: rep.LandingPaused}
	}
	if v == townhealth.VerdictUnknown {
		return &dashboard.LandingsPause{Unknown: true}
	}
	return nil
}

// dashboardHealth is gt status --line: the daemon's report, read from disk.
func dashboardHealth(townRoot string) dashboard.Health {
	now := time.Now()
	lines, v, rep := townstatus.HealthView(townRoot, now)
	h := dashboard.Health{Verdict: "unknown", ReadAt: now}
	if len(lines) > 0 {
		h.Line = lines[0]
	}
	if code := v.ExitCode(); code >= 0 && code < len(dashboardVerdicts) {
		h.Verdict = dashboardVerdicts[code]
	}
	h.Causes = dashboardHealthCauses(rep)
	return h
}

// dashboardHealthCauseMax caps the causes the pill carries. The header has one
// line for the first cause; the rest ride its title.
const dashboardHealthCauseMax = 3

// dashboardHealthCauses is rep's non-green fields and its NEW fields (green,
// a rig with no landing yet, gt-30ehe8), worst verdict first and capped at
// dashboardHealthCauseMax. One sort orders them together, so a NEW field sorts
// behind every fault and is capped away before one. Ordering and rank match
// townhealth.Line, so the pill's first cause is the line's first token for a
// reader cross-checking (gt-70aa6). A missing report reads as no causes.
func dashboardHealthCauses(rep *townhealth.Report) []dashboard.HealthCause {
	if rep == nil {
		return nil
	}
	bad := make([]townhealth.Field, 0, len(rep.Fields))
	for _, f := range rep.Fields {
		if f.Verdict != townhealth.Green || f.Tag == townhealth.New {
			bad = append(bad, f)
		}
	}
	sort.SliceStable(bad, func(i, j int) bool { return bad[i].Verdict.ExitCode() > bad[j].Verdict.ExitCode() })
	if len(bad) > dashboardHealthCauseMax {
		bad = bad[:dashboardHealthCauseMax]
	}
	if len(bad) == 0 {
		return nil
	}
	causes := make([]dashboard.HealthCause, 0, len(bad))
	for _, f := range bad {
		causes = append(causes, dashboard.HealthCause{Name: f.Name, Rig: f.Rig, Subject: f.Subject, Tag: string(f.Tag), Detail: f.Detail})
	}
	return causes
}

// dashboardSummary is the summary line's state as fields, the polecat table,
// and the age of the oldest bead waiting to land. A reader that fails leaves
// its fields out, flags the failure and names its reason. The hub keeps the
// previous seats, ready-to-land reading and main picture; the escalation count
// and the deploy figures are left out on failure and not kept (gt-q6h8e, gt-6qc3nw.2).
func dashboardSummary(townRoot string, deploys *tailDeploys, recs *dashLandings, seatCache *dashSeatCache, dispatches *events.DispatchReader, why *dashWhyLog) dashboard.Summary {
	var s dashboard.Summary
	ready := dashboardReadyPart(&s, func() (int, *time.Time, map[string]bool, error) {
		return dashboardReadyToLand(townRoot)
	})
	sessions, sessionsKnown := dashSessions()
	names := make([]string, 0, len(sessions))
	for n := range sessions {
		names = append(names, n)
	}
	dashboardPolecats(&s, townRoot, names, sessions, sessionsKnown, ready, recs, seatCache, dispatches, newPoolSessionLister())
	why.summary(&s)
	tip, installed, behind, err := tailMainPicture(townRoot, why)
	applyMainPicture(&s, tip, installed, behind, err)
	if n, err := tailOpenEscalations(townRoot); err == nil {
		s.Escalations = &n
	}
	if d := deploys.snapshot(); d.Landed > 0 {
		if d.HasMedian {
			m := d.MedianMin
			s.MedianDeployMin = &m
		}
		applyDeployWaiting(&s, d)
		if d.HasOldest {
			sec := int64(d.OldestWaiting / time.Second)
			s.OldestDeploySec = &sec
		}
	}
	return s
}

// applyDeployWaiting copies the tracker's waiting figures into the summary: the
// count and the ids it counts, oldest first. It is separate from
// dashboardSummary so a test drives the copy without that function's readers.
func applyDeployWaiting(s *dashboard.Summary, d tailDeploySummary) {
	w := d.Waiting
	s.DeployWaiting = &w
	s.DeployWaitingBeads = d.WaitingBeads
}

// applyMainPicture copies the main picture read into the summary: a good read
// fills the three fields and a failed one flags the failure with its reason,
// leaving them empty so the hub keeps the previous reading. It is separate
// from dashboardSummary so a test drives it without that function's readers.
func applyMainPicture(s *dashboard.Summary, tip, installed string, behind int, err error) {
	if err != nil {
		s.MainError = true
		s.MainWhy = dashWhy(err)
		return
	}
	s.MainTip = tip
	s.InstalledGT = installed
	s.Behind = &behind
}

// dashboardPolecats fills the summary's polecat table from the seats. The seats
// the daemon keeps for the jev_rules battery are read with them: a kept record
// that cannot be read leaves every seat readable, the seats read as they did
// before the kept fact, and the summary names the failed read so the page can
// show it beside the table (gt-ddg96x). Only a failed seats read sets
// SeatsError, which hides the table.
func dashboardPolecats(s *dashboard.Summary, townRoot string, names []string, sessions map[string]time.Time, sessionsKnown bool, ready map[string]bool, recs *dashLandings, seatCache *dashSeatCache, dispatches *events.DispatchReader, lister sessionLister) {
	dashboardPolecatsWith(defaultDashPolecatReaders, s, townRoot, names, sessions, sessionsKnown, ready, recs, seatCache, dispatches, lister)
}

// dashPolecatReaders are the reads dashboardPolecats makes before it builds
// the table: the records of the seats the daemon keeps, then the seats
// themselves, then the session heartbeat of each running seat the host tmux
// does not clock. A test injects them, so a failed kept read is shown to leave
// the seats drawn and to hand the seats reader no kept set (gt-ddg96x).
type dashPolecatReaders struct {
	kept  func(townRoot string) (map[string]time.Time, error)
	seats func(townRoot string, names []string, sessionsKnown bool, cache *dashSeatCache, dispatches *events.DispatchReader, lister sessionLister, kept map[string]time.Time) ([]dashSeat, error)
	// readHeartbeat reads a polecat session's heartbeat file, nil when there is
	// none or it does not read (gt-09j5gz).
	readHeartbeat func(townRoot, session string) *polecat.SessionHeartbeat
}

// defaultDashPolecatReaders are the real reads: the daemon's seat-end records,
// the rigs' seats, and the session heartbeat files.
var defaultDashPolecatReaders = dashPolecatReaders{kept: dashKeptSeats, seats: dashSeats, readHeartbeat: polecat.ReadSessionHeartbeat}

// dashboardPolecatsWith is dashboardPolecats with its reads injected. A
// kept read that fails is named in KeptError and the seats are still read and
// drawn, with no kept set, so every kept seat shows as the recovery it is kept
// from; only a failed seats read hides the table (SeatsError).
func dashboardPolecatsWith(r dashPolecatReaders, s *dashboard.Summary, townRoot string, names []string, sessions map[string]time.Time, sessionsKnown bool, ready map[string]bool, recs *dashLandings, seatCache *dashSeatCache, dispatches *events.DispatchReader, lister sessionLister) {
	kept, keptErr := r.kept(townRoot)
	if keptErr != nil {
		s.KeptError = keptErr.Error()
		kept = nil
	}
	seats, err := r.seats(townRoot, names, sessionsKnown, seatCache, dispatches, lister, kept)
	if err != nil {
		// The hub keeps the last good list and the page says unavailable rather
		// than "no polecats" (gt-q6h8e). The page names why (gt-6qc3nw.2).
		s.SeatsError = true
		s.SeatsWhy = dashWhy(err)
		return
	}
	s.Polecats = buildDashPolecats(dashPolecatInputs{
		Now: time.Now(), Seats: seats, Ready: ready, Sessions: sessions, SessionsKnown: sessionsKnown, Records: recs.get(),
		Heartbeats: dashSeatHeartbeats(r.readHeartbeat, townRoot, seats, sessions),
	})
	if max, err := configuredSchedulerMaxPolecats(townRoot); err == nil && max > 0 {
		s.SeatsCap = &max
	}
}

// dashSeatHeartbeats reads the session heartbeat of each running seat the host
// tmux does not clock: the sandboxed seats, whose sessions tmux never lists. It
// is one small file read per such seat per poll (gt-09j5gz). A seat with no
// heartbeat, or one that does not read, has no entry, so its time stays unknown
// and is never zero.
func dashSeatHeartbeats(read func(townRoot, session string) *polecat.SessionHeartbeat, townRoot string, seats []dashSeat, sessions map[string]time.Time) map[string]time.Time {
	beats := map[string]time.Time{}
	for _, s := range seats {
		if !s.Item.SessionRunning {
			continue
		}
		if _, ok := sessions[s.Session]; ok {
			continue
		}
		if hb := read(townRoot, s.Session); hb != nil {
			beats[s.Session] = hb.Timestamp
		}
	}
	return beats
}

// dashboardReadyToLand is tailReadyToLand plus the oldest waiting bead's last
// update, which is when it was last touched, not strictly when it was
// submitted: the label write is normally the bead's last write until the
// landing worker picks it up.
func dashboardReadyToLand(townRoot string) (int, *time.Time, map[string]bool, error) {
	stores := []string{"hq"}
	rigs, err := knownRigNames(townRoot)
	if err != nil {
		return 0, nil, nil, err
	}
	stores = append(stores, rigs...)
	total := 0
	var oldest *time.Time
	ids := map[string]bool{}
	for _, store := range stores {
		dir := doltserver.FindRigBeadsDir(townRoot, store)
		if dir == "" {
			continue
		}
		issues, err := beads.NewWithBeadsDir(townRoot, dir).List(beads.ListOptions{Label: land.LabelReadyToLand, Priority: -1})
		if err != nil {
			return 0, nil, nil, err
		}
		for _, issue := range issues {
			if !beads.HasLabel(issue, land.LabelReadyToLand) || !beads.IssueStatus(issue.Status).IsActionable() {
				continue
			}
			total++
			ids[issue.ID] = true
			if at, err := time.Parse(time.RFC3339, issue.UpdatedAt); err == nil && (oldest == nil || at.Before(*oldest)) {
				at := at
				oldest = &at
			}
		}
	}
	return total, oldest, ids, nil
}

// dashboardReadyPart fills the summary's ready-to-land fields from the read it
// is handed, and returns the ids of the beads waiting for the polecat rows. A
// read that fails keeps no count, so the page cannot draw a drained queue for
// it, and it names its reason (gt-q6h8e, gt-6qc3nw.2).
func dashboardReadyPart(s *dashboard.Summary, read func() (int, *time.Time, map[string]bool, error)) map[string]bool {
	n, oldest, ids, err := read()
	if err != nil {
		// The hub keeps the previous reading and the page marks it stale: an
		// unread queue must not read as an empty one (gt-q6h8e).
		s.ReadyError = true
		s.ReadyWhy = dashWhy(err)
		return map[string]bool{}
	}
	s.ReadyToLand = &n
	s.OldestReady = oldest
	return ids
}

// dashWhyMax is how many characters of a failed read's reason the page is sent.
const dashWhyMax = 200

// dashWhyNoText is the reason of a failed read whose error has no text to name,
// so a failure never reads as a success (gt-6qc3nw.2).
const dashWhyNoText = "read failed (no error text)"

// dashWhyScrub redacts secret-shaped text from a reason before it is logged or
// sent to the page.
var dashWhyScrub = scrub.Default()

// dashWhy is the reason a failed read names: the error's first line made safe
// by dashWhyText, or dashWhyNoText when that leaves nothing. A nil error is a
// success and names no reason (gt-6qc3nw.2).
func dashWhy(err error) string {
	if err == nil {
		return ""
	}
	line, _, _ := strings.Cut(err.Error(), "\n")
	if why := dashWhyText(line); why != "" {
		return why
	}
	return dashWhyNoText
}

// dashWhyText is the text a reason is logged and drawn at. Control characters
// go first, so the scrubber sees the text an operator would read. The scrubber
// then redacts it, and each path is cut to its file name: the page shows a
// reason beside a pane, so a directory layout does not belong in it. A URL is
// kept whole, since the scrubber has already masked its credentials and cutting
// it to a file name would drop its host. The result is held to dashWhyMax
// characters (gt-6qc3nw.2).
func dashWhyText(s string) string {
	var clean strings.Builder
	for _, r := range s {
		switch {
		case r == '\n':
			clean.WriteByte(' ')
		case r < 0x20, r == 0x7f:
			// Other control characters can rewrite the line that shows them.
		default:
			clean.WriteRune(r)
		}
	}
	redacted, _ := dashWhyScrub.Scrub(clean.String())
	fields := strings.Fields(redacted)
	for i, f := range fields {
		if strings.Contains(f, "/") && !strings.Contains(f, "://") {
			fields[i] = path.Base(f)
		}
	}
	why := []rune(strings.Join(fields, " "))
	if len(why) > dashWhyMax {
		why = why[:dashWhyMax]
	}
	return string(why)
}

// dashWhyLog logs a failed read's reason once per change, so a read that fails
// on every poll is one line in the log rather than one a minute. A read that
// comes back logs once more. The page gets the reason from the summary or the
// questions list; this only keeps the log quiet (gt-6qc3nw.2).
type dashWhyLog struct {
	logf func(format string, args ...any)

	mu sync.Mutex
	// last is the reason each source reported on its latest poll, "" when its
	// read succeeded.
	last map[string]string
}

// newDashWhyLog logs through the dashboard's logf.
func newDashWhyLog(logf func(format string, args ...any)) *dashWhyLog {
	return &dashWhyLog{logf: logf, last: map[string]string{}}
}

// note records what source's read reported on this poll: why is "" when the
// read succeeded. A nil log records nothing.
func (l *dashWhyLog) note(source, why string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last[source] == why {
		return
	}
	l.last[source] = why
	if why == "" {
		l.logf("%s read is back", source)
		return
	}
	l.logf("%s read failed: %s", source, why)
}

// summary notes the seats and ready-to-land reads of one summary.
func (l *dashWhyLog) summary(s *dashboard.Summary) {
	l.note(dashboard.SourceSeats, s.SeatsWhy)
	l.note(dashboard.SourceReady, s.ReadyWhy)
}

// dashDeployRepoSource keys the deploy repository's answer in the log's last map.
const dashDeployRepoSource = "deploy repo answer"

// dashDeployReadSource names the failure to find that repository in its read
// line ("deploy repo read failed: ..."). It keys the log's last map apart from
// dashDeployRepoSource, so the answer and the failure dedupe on their own.
const dashDeployReadSource = "deploy repo"

// dashMainPictureSource names the main picture read's why-log lines, its
// failure and its return ("main picture read failed: ...", "main picture read is back").
const dashMainPictureSource = "main picture"

// deployRepo logs which repository the deploy tracker and the main picture
// read, once per change: fellBack is "" while the rig's bare repo answers, else
// the reason it did not and the checkout that did. A nil log records nothing.
func (l *dashWhyLog) deployRepo(fellBack string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last[dashDeployRepoSource] == fellBack {
		return
	}
	l.last[dashDeployRepoSource] = fellBack
	if fellBack == "" {
		l.logf("deploy repo is the rig's bare repo again")
		return
	}
	l.logf("deploy repo: %s", fellBack)
}

// dashClaudePlanSource keys the plan meter's series in the log's last map.
const dashClaudePlanSource = "claude plan series"

// claudePlanSeries logs which source the plan meter read, once per change:
// source is the rows or the file that answered, and why is the reason a
// preferred source did not, "" otherwise. A nil log records nothing.
func (l *dashWhyLog) claudePlanSeries(source, why string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	msg := source
	if why != "" {
		msg = source + " (" + why + ")"
	}
	if l.last[dashClaudePlanSource] == msg {
		return
	}
	l.last[dashClaudePlanSource] = msg
	l.logf("claude plan samples read from %s", msg)
}

const dashboardSpendTimeout = 25 * time.Second

// spendLedgerName and spendEventsName are the watcher's files in spendDirIn.
const (
	spendLedgerName = "balance.log"
	spendEventsName = "events.log"
)

// spendToolSource is the why-log key for the ~/.claude tool's reads, kept apart
// from the ledger's so a tool that fails on every poll logs once.
const spendToolSource = "spend tool"

// resolveSpend is the hub's spend source: the town's deepseek_balance rows, or
// the file source behind them. The rows are read first on every poll, so a pod
// with no Mac ledger still draws the panel, and the ~/.claude tool or the report
// built in process from the balance ledger answers only while the town has no
// usable row (gt-u3fp8i). A --spend-cmd the operator named is an explicit
// source, not a file ledger, so it answers alone.
//
// In the cluster the ledger comes first among the file sources and alone: the
// Mac's ~/.claude is mounted there, and its tool cannot run (no Python, no key).
// On a Mac the tool comes first so the live balance it reads is kept, and a tool
// run that fails falls back to the ledger when one exists. The reason is set
// when this host has no file source to offer: no home, or no ledger and, outside
// the cluster, no tool either. A failed read of the ledger is logged through
// whyLog and served as an unavailable state, not as no source.
func resolveSpend(flagValue string, rows costSamplesRead, whyLog *dashWhyLog) (func() json.RawMessage, string) {
	return resolveSpendIn(config.InContainerMode(), flagValue, os.UserHomeDir, os.Stat, execSpend, rows, whyLog)
}

// resolveSpendIn is resolveSpend with the in-cluster signal, the home directory,
// the file check, the command runner and the rows read injected, so a test
// drives either host and absent and present without the real home, the process
// environment, a process or a beads store. The in-cluster signal is read the way
// the daemon reads it (config.InContainerMode), by resolveSpend alone. A tool or
// ledger the check cannot stat for a reason other than its absence still counts
// as present, so the poll that reads it reports a failed read rather than an
// absent pane. A nil rows read is a hub with no row store wired.
func resolveSpendIn(inCluster bool, flagValue string, home func() (string, error), stat func(string) (fs.FileInfo, error), run spendRunner, rows costSamplesRead, whyLog *dashWhyLog) (func() json.RawMessage, string) {
	if f := strings.Fields(flagValue); len(f) > 0 {
		return dashboardSpend(f, run), ""
	}
	h, err := home()
	if err != nil {
		return deepSeekSpendRowsFirst(rows, nil, spendFileSourceNone, time.Now, whyLog), dashboard.NotInClusterReason
	}
	tool := filepath.Join(h, ".claude", "tools", "deepseek-spend.py")
	dir := spendDirIn(h)
	_, ledgerErr := stat(filepath.Join(dir, spendLedgerName))
	hasLedger := !errors.Is(ledgerErr, fs.ErrNotExist)
	if inCluster {
		if hasLedger {
			return deepSeekSpendRowsFirst(rows, dashboardSpendLedger(dir, whyLog), spendFileSourceLedger, time.Now, whyLog), ""
		}
		return deepSeekSpendRowsFirst(rows, nil, spendFileSourceNone, time.Now, whyLog), dashboard.NotInClusterReason
	}
	if _, err := stat(tool); !errors.Is(err, fs.ErrNotExist) {
		toolSpend := dashboardSpend([]string{tool, "--json"}, run)
		if !hasLedger {
			return deepSeekSpendRowsFirst(rows, toolSpend, spendFileSourceTool, time.Now, whyLog), ""
		}
		ledgerSpend := dashboardSpendLedger(dir, whyLog)
		fileSpend := func() json.RawMessage {
			if out := toolSpend(); out != nil {
				whyLog.note(spendToolSource, "")
				return out
			}
			whyLog.note(spendToolSource, "no answer; the balance ledger answers")
			return ledgerSpend()
		}
		return deepSeekSpendRowsFirst(rows, fileSpend, spendFileSourceToolThenLedger, time.Now, whyLog), ""
	}
	if hasLedger {
		return deepSeekSpendRowsFirst(rows, dashboardSpendLedger(dir, whyLog), spendFileSourceLedger, time.Now, whyLog), ""
	}
	return deepSeekSpendRowsFirst(rows, nil, spendFileSourceNone, time.Now, whyLog), dashboard.NotInClusterReason
}

// spendRunner runs a spend command and returns what it printed. The dashboard's
// is execSpend; a test passes a fake.
type spendRunner = func(ctx context.Context, argv []string) ([]byte, error)

// execSpend runs argv as a process and returns its standard output.
func execSpend(ctx context.Context, argv []string) ([]byte, error) {
	return exec.CommandContext(ctx, argv[0], argv[1:]...).Output()
}

// defaultJevSpendCmd is --jev-spend-cmd's default: the last day of the Jev
// ledger. Its price comes from --jev-usd-per-billion-tokens, because the ledger
// stores tokens and never dollars.
const defaultJevSpendCmd = "gt jev spend --json --hours 24"

// defaultJevUSDPerBillionTokens is --jev-usd-per-billion-tokens's default, the
// $42 per billion the Jev attention design prices a call at.
const defaultJevUSDPerBillionTokens = 42

// jevSpendArgv turns --jev-spend-cmd into the argv the dashboard runs: the
// command split like a shell line, so a quoted path with a space stays one
// word, plus --usd-per-billion-tokens unless the command names its own price.
// An empty command is no argv, which leaves the Jev row out. A command with an
// unbalanced quote, or a price the spend command would refuse, is an error at
// startup rather than a row that silently reads as unavailable.
func jevSpendArgv(cmd string, usdPerBillion float64) ([]string, error) {
	argv, err := shlex.Split(cmd)
	if err != nil {
		return nil, fmt.Errorf("--jev-spend-cmd %q: %w", cmd, err)
	}
	if len(argv) == 0 {
		return nil, nil
	}
	for _, a := range argv {
		if a == "--usd-per-billion-tokens" || strings.HasPrefix(a, "--usd-per-billion-tokens=") {
			return argv, nil
		}
	}
	if !(usdPerBillion > 0 && !math.IsInf(usdPerBillion, 0) && !math.IsNaN(usdPerBillion)) {
		return nil, fmt.Errorf("--jev-usd-per-billion-tokens must be finite and above zero, not %v", usdPerBillion)
	}
	return append(argv, "--usd-per-billion-tokens", strconv.FormatFloat(usdPerBillion, 'f', -1, 64)), nil
}

// dashboardJevSpend runs the Jev spend command and folds its JSON into the
// row, nil when the command fails, times out, or prints anything but the
// report. A nil argv is no Jev row. It shares the DeepSeek command's timeout
// and fails apart from it: neither reader sees the other's command.
func dashboardJevSpend(argv []string) func() *dashboard.JevSpend {
	return dashboardJevSpendWith(argv, func(ctx context.Context, argv []string) ([]byte, error) {
		return exec.CommandContext(ctx, argv[0], argv[1:]...).Output()
	})
}

// dashboardJevSpendWith is dashboardJevSpend over run, the one place the
// command is started, so a test stands in for the command without a process.
func dashboardJevSpendWith(argv []string, run func(ctx context.Context, argv []string) ([]byte, error)) func() *dashboard.JevSpend {
	if len(argv) == 0 {
		return nil
	}
	window := dashboard.JevSpendWindow(argv)
	return func() *dashboard.JevSpend {
		ctx, cancel := context.WithTimeout(context.Background(), dashboardSpendTimeout)
		defer cancel()
		out, err := run(ctx, argv)
		if err != nil {
			return nil
		}
		j, err := dashboard.ParseJevSpend(out)
		if err != nil {
			return nil
		}
		j.Window = window
		return j
	}
}

// jobsEvery is how often the hub reads the maintenance job list: the jobs run
// hourly or daily, so five minutes shows a run within minutes of its line.
const jobsEvery = 5 * time.Minute

// jobsArgv is the command line the dashboard's jobs source runs: the list
// gt jobs --json prints, folded into the Maintenance jobs section (gt-ai07su).
func jobsArgv() []string { return []string{"gt", "jobs", "--json"} }

// dashboardJobs runs the jobs command and folds its JSON into the section, nil
// when the command fails, times out, or prints anything but the list. It shares
// the spend commands' timeout, as the Jev spend reader beside it does.
func dashboardJobs(argv []string, run func(context.Context, []string) ([]byte, error)) func() *dashboard.Jobs {
	return func() *dashboard.Jobs {
		ctx, cancel := context.WithTimeout(context.Background(), dashboardSpendTimeout)
		defer cancel()
		out, err := run(ctx, argv)
		if err != nil {
			return nil
		}
		j, err := dashboard.ParseJobs(out)
		if err != nil {
			return nil
		}
		return j
	}
}

// dashboardJevScorecard reads the cached scorecard that gt jev scorecard
// --refresh writes. The dashboard starts no process for it: the cache is the
// one source, so opening the page costs a file read rather than a score of
// every battery.
func dashboardJevScorecard(townRoot string) func() *dashboard.JevScorecard {
	return dashboardJevScorecardWith(townRoot, scorecard.Cache{})
}

// dashboardJevScorecardWith is dashboardJevScorecard over cache, so a test
// stands in for a file it cannot read. A cache that does not exist yet is a
// value with NoScorecard set, which the page answers with how to make one; any
// other read error is nil, which the hub shows as the scorecard unavailable
// and keeps the last good panel over.
func dashboardJevScorecardWith(townRoot string, cache scorecard.Cache) func() *dashboard.JevScorecard {
	return func() *dashboard.JevScorecard {
		doc, err := cache.Read(scorecard.CachePath(townRoot))
		if err != nil {
			if errors.Is(err, scorecard.ErrNoScorecard) {
				disabled, unreadable := jevDisabledBatteries(townRoot)
				return &dashboard.JevScorecard{NoScorecard: true, Disabled: disabled, ConfigUnreadable: unreadable}
			}
			return nil
		}
		disabled, unreadable := jevDisabledBatteries(townRoot)
		scored := doc.ScoredAt
		sc := &dashboard.JevScorecard{
			Batteries:        make([]dashboard.JevBattery, 0, len(doc.Batteries)),
			Window:           doc.Since,
			ScoredAt:         &scored,
			Disabled:         disabled,
			ConfigUnreadable: unreadable,
		}
		for _, block := range doc.Batteries {
			sc.Batteries = append(sc.Batteries, jevBatteryFromCache(block))
		}
		sc.Tally()
		return sc
	}
}

// jevDisabledBatteries names the Jev batteries the town has turned off under
// patrols, in health.Batteries order. It reads the patrol config the way gt jev
// health does: a battery is off when its patrols key is not enabled, and a town
// with no patrol config has every battery off. A config that cannot be read
// reports unreadable with no names, since an empty list would read as every
// battery on.
func jevDisabledBatteries(townRoot string) (disabled []string, unreadable bool) {
	cfg, err := daemon.ReadPatrolConfig(townRoot)
	if err != nil {
		return nil, true
	}
	for _, b := range health.Batteries {
		if !daemon.IsPatrolEnabled(cfg, b.ConfigKey) {
			disabled = append(disabled, b.Name)
		}
	}
	return disabled, false
}

// jevBatteryFromCache folds one cache block into the panel's line. A block a
// failed refresh kept carries its report and the time it was scored; one with
// no report is a placeholder that has only its name and failure.
func jevBatteryFromCache(block scorecard.BatteryBlock) dashboard.JevBattery {
	b := dashboard.JevBattery{Name: block.Name, Failed: block.Failed, Kept: block.Kept}
	if block.Report == nil {
		return b
	}
	scored := block.ScoredAt
	b.ScoredAt = &scored
	b.Items = block.Report.Items
	b.Labeled = block.Report.Labeled
	b.Unanswered = block.Report.LinesSkipped
	if b.Name == dashboard.JevPackagesBattery {
		b.Unit = "packages"
	}
	for _, q := range block.Report.Questions {
		b.Questions = append(b.Questions, dashboard.JevQuestion{
			ID: q.ID, Verdict: q.Verdict, Kind: q.Kind, Labeled: q.Labeled,
			Positives: q.Positives, Negatives: q.Negatives,
			BaseRate: q.BaseRate, Precision: q.Precision, PrecisionAtBest: q.PrecisionAtBest,
		})
	}
	return b
}

// dashboardJevCap reads the town's daily Jev cap from the daemon's patrol
// config: the dispatch battery's max_usd_per_day, which the config's comments
// name the town-wide cap every Jev caller shares. A config that names no cap
// takes the dispatch default. A town with no patrol config, or none with a
// dispatch battery, has no configured cap and reads nil with no error. A config
// that cannot be read is an error, so the summary says the cap is unknown.
func dashboardJevCap(townRoot string) func() (*float64, error) {
	return func() (*float64, error) {
		cfg, err := daemon.ReadPatrolConfig(townRoot)
		if err != nil {
			return nil, fmt.Errorf("reading the Jev cap from the patrol config: %w", err)
		}
		if cfg == nil || cfg.Patrols == nil || cfg.Patrols.JevDispatch == nil {
			return nil, nil
		}
		capUSD := cfg.Patrols.JevDispatch.MaxUSDPerDay
		if capUSD == 0 {
			capUSD = dispatch.DefaultMaxUSDPerDay
		}
		return &capUSD, nil
	}
}

// dashboardForgejoReaders wires the readers the viewer's token feeds — the
// Forgejo activity feed, the Cloud section's deploy runs, and the staging ship
// reader the Landings table dates an app rig's landing with — to the read-only
// viewer role: repos, when non-empty, is the explicit owner/name list to read,
// and empty reads every rig that has cut over to Forgejo, so the panels name a
// rig repo the viewer cannot see instead of silently reading a subset
// (gt-faml5). No viewer token file means none of them, like the spend panel
// with no spend command. The token is read once, here, and never leaves the
// client. The client reads the API root the rigs' Forgejo remote names
// (dashboardForgejoBase), so the panes reach the Forgejo the rigs use.
//
// The function also returns the System updates section's pipeline read: the
// gastown rig's post-land and images runs, gated to the same cadence the Deploys
// reader polls at so the section's faster poll costs no Forgejo calls. With no
// viewer token file the read is nil and the section joins no runs; a gastown rig
// whose remote is missing, unreadable or unparseable gets a failed read, so the
// section raises RunsUnknown (systemUpdatesPipelineFor).
func dashboardForgejoReaders(townRoot string, repos []string, logf func(format string, args ...any)) (func() *dashboard.ForgejoFeed, func() *dashboard.Deploys, tailShipStaging, func() *dashboard.GastownPipeline) {
	if len(repos) == 0 {
		repos = rigForgejoRepos(townRoot)
	}
	var opts []forgejo.Option
	if base := dashboardForgejoBase(townRoot, rigForgejoRemote, logf); base != "" {
		opts = append(opts, forgejo.WithBaseURL(base))
	}
	client, err := forgejo.NewClient(config.ForgejoRoleViewer, opts...)
	if err != nil {
		return nil, nil, nil, nil
	}
	staging := dashboard.NewStagingReader(client, rigShipRepos(townRoot))
	// The System updates pane reads the repository the gastown rig cuts over to; a
	// town whose rig has another name reads no runs and the section joins none. A
	// remote that is named but cannot be read or parsed is a failed read, not no runs.
	remote, remoteErr := rigForgejoRemote(townRoot, "gastown")
	pipeline := systemUpdatesPipelineFor(remote, remoteErr, func(repo string) func() *dashboard.GastownPipeline {
		return newSystemUpdatesPipeline(dashboard.NewGastownPipelineReader(client, repo).Read, time.Now, systemUpdatesPipelineEvery)
	}, logf)
	return dashboard.NewForgejoReader(client, repos).Read, dashboard.NewDeployReader(client, repos).Read, staging.Ship, pipeline
}

// dashboardNewsReader wires the News pane's reader, or none when
// settings/config.json's dashboard.news.enabled is false. The pane reads the
// public Hacker News API, so it needs no token and no flag.
func dashboardNewsReader(townRoot string) (func() *dashboard.NewsFeed, error) {
	on, err := dashboardNewsEnabled(townRoot)
	if err != nil {
		return nil, err
	}
	if !on {
		return nil, nil
	}
	return dashboard.NewNewsReader(nil).Read, nil
}

// dashboardNewsEnabled reads settings/config.json's dashboard.news.enabled: the
// pane runs unless that key turns it off. A settings file the town cannot read
// is an error rather than a default, so a mistyped config cannot quietly
// reinstate a panel the operator switched off (gt-9ktrr).
func dashboardNewsEnabled(townRoot string) (bool, error) {
	path := config.TownSettingsPath(townRoot)
	settings, err := config.LoadOrCreateTownSettings(path)
	if err != nil {
		return false, fmt.Errorf("reading %s for dashboard.news.enabled: %w", path, err)
	}
	return settings.Dashboard.NewsEnabled(), nil
}

// rigShipRepos is every rig's repository as rig name -> owner/name, for the
// staging ship reader: the repository is the rig's own config.json git_url,
// not a list kept here, so a rig added to the town is read without a code
// change. A rig with no config, no git_url, or a URL that names no repository
// is left out, and its landings then have no staging ship definition. gastown's
// own URL is a repository too and is not special-cased: no staging runs are
// read for it, and its landings ship by the daemon restart instead.
func rigShipRepos(townRoot string) map[string]string {
	names, err := knownRigNames(townRoot)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, name := range names {
		cfg, err := config.LoadRigConfig(filepath.Join(townRoot, name, "config.json"))
		if err != nil || cfg.GitURL == "" {
			continue
		}
		owner, repo, err := land.RepoFromRemoteURL(cfg.GitURL)
		if err != nil {
			continue
		}
		out[name] = owner + "/" + repo
	}
	return out
}

// rigForgejoRepos is every rig's Forgejo repository as owner/name, in rig-name
// order: the rigs whose merge_queue.forgejo block names a remote. A rig with no
// block, or one whose remote URL names no repository, is left out. With none
// named the panel falls back to the repos the viewer's token can see.
func rigForgejoRepos(townRoot string) []string {
	names, err := knownRigNames(townRoot)
	if err != nil {
		return nil
	}
	var out []string
	for _, name := range names {
		fc := rig.ResolveForgejoConfig(townRoot, name)
		if fc == nil || fc.RemoteURL == "" {
			continue
		}
		owner, repo, err := land.RepoFromRemoteURL(fc.RemoteURL)
		if err != nil {
			continue
		}
		out = append(out, owner+"/"+repo)
	}
	return out
}

// rigForgejoRemote is the remote URL a rig's merge_queue.forgejo setting names,
// read through the same repo-file seam the rig's own resolver uses. An error is
// a setting this run could not read, which is not a rig that names no remote.
func rigForgejoRemote(townRoot, name string) (string, error) {
	fc, err := rig.ResolveForgejoConfigWithError(rig.OpenRepoFile, townRoot, name)
	if err != nil || fc == nil {
		return "", err
	}
	return fc.RemoteURL, nil
}

// dashboardForgejoBase is the API root the Forgejo and deploys panes read: the
// root the first rig in rig-name order names through its merge_queue.forgejo
// remote, derived the way the daemon derives its own (land.APIBaseFromRemoteURL).
// remoteOf reads each rig's remote; the dashboard passes rigForgejoRemote.
// Without a root the client falls back to its built-in loopback root, which is
// the pod's own address in the control cluster. Empty when no rig names a remote,
// or when the registry cannot be read; logf names each case.
//
// A rig whose setting cannot be read, or whose remote names no host, is logged
// and passed over, so a later rig can supply the root. A failure after the root
// is found is logged and never discards it. Rigs on different hosts do not split
// the panes: the first rig's host wins, and logf names the host it did not read,
// once.
func dashboardForgejoBase(townRoot string, remoteOf func(townRoot, rig string) (string, error), logf func(format string, args ...any)) string {
	names, err := knownRigNames(townRoot)
	if err != nil {
		logf("the rig registry could not be read, so the Forgejo panes use the built-in API root: %v", err)
		return ""
	}
	base, first := "", ""
	for _, name := range names {
		remote, err := remoteOf(townRoot, name)
		if err != nil {
			logf("rig %s's Forgejo setting could not be read, so the Forgejo panes do not take their root from it: %v", name, err)
			continue
		}
		if remote == "" {
			continue
		}
		root, err := land.APIBaseFromRemoteURL(remote)
		if err != nil {
			logf("rig %s's Forgejo remote names no host, so the Forgejo panes do not take their root from it", name)
			continue
		}
		switch {
		case base == "":
			base, first = root, name
		case root != base:
			logf("the Forgejo panes read %s from rig %s; rig %s names %s, which they do not read", base, first, name, root)
			return base
		}
	}
	return base
}

// dashboardSpendHours reads the day's spend by hour from the balance ledger the
// spend watcher appends to, the same file the spend command reads its history
// from. Without a home directory there is no ledger, which is the cluster's
// absence, so every read says so.
func dashboardSpendHours() func() dashboard.SpendRead {
	return dashboardSpendHoursIn(os.UserHomeDir)
}

// dashboardSpendHoursIn is dashboardSpendHours with the home directory injected.
func dashboardSpendHoursIn(home func() (string, error)) func() dashboard.SpendRead {
	h, err := home()
	if err != nil {
		return func() dashboard.SpendRead { return dashboard.SpendRead{Reason: dashboard.NotInClusterReason} }
	}
	return dashboardSpendHoursFrom(filepath.Join(spendDirIn(h), spendLedgerName))
}

// spendDirIn is the spend watcher's directory under home: its balance ledger and
// events log.
func spendDirIn(home string) string {
	return filepath.Join(home, ".claude", "docs", "research", "deepseek-spend")
}

// dashboardSpendHoursFrom is the ledger read for the given path. A ledger that
// is not there is the cluster's absence and says so; a read that fails is an
// empty read, so the hourly chart is absent instead of drawing a day of zeros,
// and the malformed lines it skipped are carried to the chart.
func dashboardSpendHoursFrom(ledger string) func() dashboard.SpendRead {
	return func() dashboard.SpendRead {
		if _, err := os.Stat(ledger); errors.Is(err, fs.ErrNotExist) {
			return dashboard.SpendRead{Reason: dashboard.NotInClusterReason}
		}
		hours, skipped, err := dashboard.ReadSpendHours(ledger, time.Now())
		if err != nil {
			return dashboard.SpendRead{}
		}
		return dashboard.SpendRead{Hours: hours, Skipped: skipped}
	}
}

// dashboardSpend runs the spend command through run and returns its JSON, nil
// when it fails or prints something that is not JSON. nil argv is no spend panel.
func dashboardSpend(argv []string, run spendRunner) func() json.RawMessage {
	if len(argv) == 0 {
		return nil
	}
	return func() json.RawMessage {
		ctx, cancel := context.WithTimeout(context.Background(), dashboardSpendTimeout)
		defer cancel()
		out, err := run(ctx, argv)
		if err != nil || !json.Valid(out) {
			return nil
		}
		return json.RawMessage(out)
	}
}

// dashboardSpendLedger builds the spend report in process from the watcher's
// files in dir: the tool's report without its live call. The reader keeps what
// it parsed between polls. A read that fails gives an unavailable state, whose
// error field is the error's first line, and the same line goes to whyLog once
// per change.
func dashboardSpendLedger(dir string, whyLog *dashWhyLog) func() json.RawMessage {
	reader := deepseekspend.NewReader(filepath.Join(dir, spendLedgerName), filepath.Join(dir, spendEventsName), time.Local, deepseekspend.CurrentConstants(time.Local), deepseekspend.DefaultDays, deepseekspend.OpenFile)
	return func() json.RawMessage {
		out, err := spendLedgerPoll(reader, time.Now())
		if errors.Is(err, fs.ErrNotExist) {
			// The ledger was there at startup and is gone now: the host no
			// longer offers a spend source, which is not a failed read.
			whyLog.note(dashboard.SourceSpend, "the balance ledger was removed; no spend source")
			return nil
		}
		whyLog.note(dashboard.SourceSpend, dashWhy(err))
		if err != nil {
			return spendUnavailable(err)
		}
		return out
	}
}

// spendUnavailable is the spend JSON of a failed read: no report, and the error's
// first line in its error field, which the Cost row shows as its reason.
func spendUnavailable(err error) json.RawMessage {
	out, marshalErr := json.Marshal(struct {
		Error string `json:"error"`
	}{Error: dashWhy(err)})
	if marshalErr != nil {
		return json.RawMessage(`{"error":"` + dashWhyNoText + `"}`)
	}
	return out
}

// spendLedgerPoll is the report JSON the reader gives at now, or the error the
// read failed with.
func spendLedgerPoll(reader *deepseekspend.Reader, now time.Time) (json.RawMessage, error) {
	report, err := reader.Report(now)
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(report)
	if err != nil {
		return nil, err
	}
	return out, nil
}
