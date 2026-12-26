package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/workspace"
)

// This file is the real-environment wiring. It wires the town the extract reads:
// every file it opens and every directory it lists goes through the RealFiles
// seam, and every git and bd command through one injected runner, so a unit
// test supplies a fixture town and a scripted runner instead of ~/gt, and the
// hourly smoke is the only test that reads the real town.

// The environment variables the town and docs directories fall back to.
const (
	envTown = "TOWN_METRICS_TOWN"
	envDocs = "TOWN_METRICS_DOCS"
)

// The cache files real_env reads and save_caches writes, under the town's
// .runtime/metrics/cache.
const (
	handoffCacheName   = "handoff_bytes.json"
	diffstatsCacheName = "diffstats.json"
	estimateCacheName  = "estimated_at.json"
)

// The command budgets _run has: the ported default, and the shorter one every
// git read in real_env takes.
const (
	runTimeout = 120 * time.Second
	gitTimeout = 60 * time.Second
)

// RealFiles is the file seam every file real_env opens and every directory it
// lists goes through, so a unit test supplies a fixture filesystem and no case
// reads the host; a field left nil is the host's.
type RealFiles struct {
	// ReadFile reads a whole file.
	ReadFile func(path string) ([]byte, error)
	// ReadDir lists a directory's entries in name order. A path that holds no
	// directory lists nothing; a directory that cannot be listed is an error,
	// because a listing that failed is not an empty one.
	ReadDir func(dir string) ([]DirEntry, error)
}

// withHostDefaults fills each seam the caller left unset with the host's, so the
// zero RealFiles reads the filesystem the process runs on.
func (f RealFiles) withHostDefaults() RealFiles {
	if f.ReadFile == nil {
		f.ReadFile = os.ReadFile
	}
	if f.ReadDir == nil {
		f.ReadDir = hostDir
	}
	return f
}

// hostFiles is the seam of the host's own filesystem, for a caller that reads
// what the port already wrote there.
func hostFiles() RealFiles {
	return RealFiles{}.withHostDefaults()
}

// hostDir is the host's directory listing: entries in name order, none for a
// path that holds no directory, and an error when a directory cannot be listed.
func hostDir(dir string) ([]DirEntry, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		// ReadDir refuses a path that is a file, where the stat check lists
		// nothing.
		if info, statErr := os.Stat(dir); statErr == nil && !info.IsDir() {
			return nil, nil
		}
		return nil, err
	}
	out := make([]DirEntry, len(entries))
	for i, entry := range entries {
		out[i] = DirEntry{Name: entry.Name(), IsDir: entry.IsDir()}
	}
	return out, nil
}

// RealEnvOptions is real_env's input: the day it reports, the town and docs
// directories, the home directory the defaults join to, the filesystem the town
// is read from, and the runner every command goes through.
type RealEnvOptions struct {
	// Today names the extract's output directory under the town's runtime.
	Today string
	// Town is the town root; empty is TOWN_METRICS_TOWN, else the workspace
	// root, else Home/gt.
	Town string
	// WorkspaceRoot finds the town the process runs in, the level between
	// TOWN_METRICS_TOWN and Home/gt: the walk up from the working directory,
	// then GT_TOWN_ROOT. A metrics step in the daemon pod runs with a HOME of
	// /root while the town is elsewhere, so Home/gt names no town there
	// (gt-kjm3g8). nil is workspace.FindFromCwdOrError when Getenv is nil;
	// when Getenv is injected the process's own working directory is not
	// consulted, and a caller that wants the workspace level names it here.
	WorkspaceRoot func() (string, error)
	// DocsDir is where the digest and regime-events.json live; empty is
	// TOWN_METRICS_DOCS, else <town>/.runtime/metrics-docs.
	DocsDir string
	// Home is the directory the town's last default, Home/gt, joins to when
	// its own options and settings name none; empty is HomeDir's.
	Home string
	// HomeDir finds the home directory Home leaves to it; nil is the process's
	// own home.
	HomeDir func() (string, error)
	// Getenv reads the environment's town and docs directories when Town and
	// DocsDir are empty; nil is the process's environment.
	Getenv func(string) string
	// Files reads the town; nil reads the host's filesystem.
	Files RealFiles
	// Run runs every git and bd command; nil is an error.
	Run RunnerDir
	// BdGateway refuses the extract when the bd it would run is not wired to a
	// gateway. It is required: nil is errNoBdGatewayDecision, so "no check" is
	// the explicit BdGatewayNone.
	BdGateway BdGatewayCheck
}

// RealTown is what real_env builds: the extract's sources, the town they were
// read from, and the docs directory the report writes its digest into.
// ExtractEnv carries no docs directory because the extract never reads one.
type RealTown struct {
	Town    string
	DocsDir string
	Extract ExtractEnv
}

// RealEnv is real_env: it wires the extract to the town at opts.Town, reading
// the ledgers, the usage and overrun files, each rig's .om.json history, the rig
// registry and the caches under .runtime/metrics/cache, and runs bd per bead
// directory. It only reads the town: the extract writes under OutDir and
// SaveCaches writes the caches, so wiring a town, or running the smoke over it,
// changes nothing there.
func RealEnv(ctx context.Context, opts RealEnvOptions) (RealTown, error) {
	var real RealTown
	if opts.Run == nil {
		return real, errors.New("real env: RealEnvOptions.Run is unset")
	}
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if opts.BdGateway == nil {
		return real, errNoBdGatewayDecision
	}
	if err := opts.BdGateway(getenv); err != nil {
		return real, fmt.Errorf("real env: the metrics extract refuses to run: %w", err)
	}
	findHome := func() (string, error) { return homeDir(opts.Home, opts.HomeDir) }
	home, err := findHome()
	if err != nil {
		return real, fmt.Errorf("real env: %w", err)
	}
	files := opts.Files.withHostDefaults()
	workspaceRoot := opts.WorkspaceRoot
	if workspaceRoot == nil && opts.Getenv == nil {
		workspaceRoot = workspace.FindFromCwdOrError
	}
	town, err := townRoot(opts.Town, getenv(envTown), home, workspaceRoot)
	if err != nil {
		return real, fmt.Errorf("real env: %w", err)
	}
	real.Town = town
	real.DocsDir = docsDir(opts.DocsDir, getenv(envDocs), town)
	runtime := filepath.Join(town, ".runtime")
	cacheDir := filepath.Join(runtime, "metrics", "cache")

	// The town registry is the one rig list the extract reads: a rig the town
	// registers is counted without a code edit, and a rig it drops is no
	// longer read as a literal would keep it.
	rigs, rigErr := queueRigsFrom(files.ReadFile, town)
	if rigErr != nil && !errors.Is(rigErr, fs.ErrNotExist) && !errors.Is(rigErr, errNoRigRegistry) {
		return real, fmt.Errorf("real env: rig registry: %w", rigErr)
	}
	rigNames := make([]string, 0, len(rigs))
	prefixToRig := map[string]string{"hq": "hq", "claude": "claude"}
	for _, rig := range rigs {
		rigNames = append(rigNames, rig.name)
		prefixToRig[rig.prefix] = rig.name
	}

	var unreadable []string
	ledger := make(map[string][]string, len(rigNames))
	for _, rig := range rigNames {
		lines, err := readLines(files, filepath.Join(runtime, "landings", rig+".jsonl"))
		if err != nil {
			// The extract counts each of these in the footer's
			// sources_unreadable, so a rig with no ledger is named there.
			unreadable = append(unreadable, "ledger:"+rig)
			continue
		}
		ledger[rig] = lines
	}
	reviews, err := readLines(files, filepath.Join(runtime, "landings", "reviews.jsonl"))
	if err != nil {
		reviews = nil
		unreadable = append(unreadable, "reviews")
	}
	// The feed is read whole: a landing's dispatch clock needs the slings of
	// the run it landed under, and a window that started inside that run would
	// date the landing from a repeat sling. A town that never logged an event
	// has no feed, which is no dispatch and not an unreadable source.
	eventLines, err := readLines(files, filepath.Join(town, events.EventsFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		eventLines = nil
		unreadable = append(unreadable, "events")
	}
	usage, err := realUsageFiles(files, filepath.Join(runtime, "usage", "beads"))
	if err != nil {
		return real, fmt.Errorf("real env: usage: %w", err)
	}
	overrun, err := realOverrunStates(files, filepath.Join(runtime, "overrun-guard"))
	if err != nil {
		return real, fmt.Errorf("real env: overrun: %w", err)
	}
	omCommits, omUnreadable, err := realOMHistory(ctx, opts.Run, town, rigNames)
	if err != nil {
		return real, fmt.Errorf("real env: %w", err)
	}
	unreadable = append(unreadable, omUnreadable...)
	diffDocs, err := readCache[map[string]diffStatDoc](files, filepath.Join(cacheDir, diffstatsCacheName))
	if err != nil {
		return real, fmt.Errorf("real env: diff cache: %w", err)
	}
	diffs := &GitDiffSource{
		BareRepoFor: func(rig string) string { return rigRepo(town, rig) },
		Run: func(ctx context.Context, argv []string) ([]byte, error) {
			return run(ctx, opts.Run, "", argv, gitTimeout)
		},
		Cache: diffCacheFromDocs(diffDocs),
	}
	// Every cache stays live: the extract fills the handoff and estimate maps
	// and the diff source its own, so SaveCaches writes what this run fetched.
	handoff, err := readCache[map[string]int](files, filepath.Join(cacheDir, handoffCacheName))
	if err != nil {
		return real, fmt.Errorf("real env: handoff cache: %w", err)
	}
	if handoff == nil {
		handoff = map[string]int{}
	}
	estimates, err := readCache[map[string]string](files, filepath.Join(cacheDir, estimateCacheName))
	if err != nil {
		return real, fmt.Errorf("real env: estimate cache: %w", err)
	}
	if estimates == nil {
		estimates = map[string]string{}
	}
	beadDirs := make([]string, 0, len(rigNames)+2)
	for _, rig := range rigNames {
		beadDirs = append(beadDirs, filepath.Join(town, rig))
	}
	beadDirs = append(beadDirs, town)
	// The claude beads live in the workspace the town's route table names: the
	// claudeRoutePrefix entry is the source bd reads the claude- prefix through
	// (gt-7et6ab). The routed directory is listed only where it holds a .beads
	// database; otherwise the footer names the routed path, so the entry points
	// at the dir the town routes to. A route table that names no claude
	// workspace is named there too, by the table the wiring could not read it
	// from: a source it never resolved was not read, and reading it as no
	// source would report a missing route exactly like a healthy town.
	routesPath := filepath.Join(town, ".beads", beads.RoutesFileName)
	claudeDir, found, err := claudeBeadDir(files, routesPath, town)
	if err != nil {
		return real, fmt.Errorf("real env: claude route: %w", err)
	}
	if !found {
		unreadable = append(unreadable, claudeSourceName+":"+routesPath)
	} else {
		listed, err := claudeBeadWorkspace(files, claudeDir)
		if err != nil {
			return real, fmt.Errorf("real env: claude workspace: %w", err)
		}
		if !listed {
			unreadable = append(unreadable, claudeSourceName+":"+claudeDir)
		} else if !slices.Contains(beadDirs, claudeDir) {
			beadDirs = append(beadDirs, claudeDir)
		}
	}

	if errors.Is(rigErr, fs.ErrNotExist) || errors.Is(rigErr, errNoRigRegistry) {
		unreadable = append(unreadable, "rigs:"+filepath.Join(town, config.MachineConfigFile))
	}

	real.Extract = ExtractEnv{
		LedgerLines:   ledger,
		ReviewLines:   reviews,
		EventLines:    eventLines,
		Diffs:         diffs,
		RunBd:         realBd(ctx, opts.Run),
		BeadDirs:      beadDirs,
		PrefixToRig:   prefixToRig,
		UsageFiles:    usage,
		OverrunStates: overrun,
		OMCommits:     omCommits,
		OutDir:        filepath.Join(runtime, "metrics", opts.Today),
		Today:         opts.Today,
		Unreadable:    unreadable,
		HandoffCache:  handoff,
		EstimateCache: estimates,
		BdShowCap:     defaultBdShowCap,
		TownRoot:      town,
		EraCuts:       readEraCuts(OSEnv(town)),
	}
	return real, nil
}

// claudeSourceName names the claude beads workspace in the footer's
// sources_unreadable, the list a source the wiring could not read is named in.
const claudeSourceName = "claude"

// claudeRoutePrefix is the route prefix the claude beads workspace is registered
// under in the town's routes.jsonl.
const claudeRoutePrefix = "claude-"

// claudeBeadDir is the claude beads workspace the town's route table at
// routesPath names: the path of its claudeRoutePrefix entry, joined to the town
// root as bd resolves it. found is false when the table names no such entry, so
// the caller names the table as the source the wiring could not read from. A
// route path that leaves the town is refused, because it is data from the table
// and a listing outside the town would read a database the town does not own. A
// table that cannot be read, or a line that does not parse, is an error for the
// same reason: a route that could not be read is never a town without the
// route.
func claudeBeadDir(files RealFiles, routesPath, town string) (string, bool, error) {
	data, err := files.ReadFile(routesPath)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("%s: %w", routesPath, err)
	}
	var malformed error
	routes := beads.ParseRoutes(data, func(line int, err error) {
		if malformed == nil {
			malformed = fmt.Errorf("%s:%d: %w", routesPath, line, err)
		}
	})
	if malformed != nil {
		return "", false, malformed
	}
	for _, route := range routes {
		if route.Prefix != claudeRoutePrefix {
			continue
		}
		dir := filepath.Join(town, route.Path)
		rel, err := filepath.Rel(town, dir)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return "", false, fmt.Errorf("%s: route path %q is outside the town root", routesPath, route.Path)
		}
		return dir, true, nil
	}
	return "", false, nil
}

// claudeBeadWorkspace reports whether dir holds a beads workspace, the .beads
// directory bd reads beside the beads it lists. A dir holding none is not a
// source bd can list, and a dir that is not there at all is no source either;
// both are reported as not a workspace rather than as an error, so the caller
// can name the source instead of running bd into a failing listing. Any other
// read failure is returned: an unreadable workspace never passes for an absent
// one.
func claudeBeadWorkspace(files RealFiles, dir string) (bool, error) {
	entries, err := files.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if entry.Name == ".beads" && entry.IsDir {
			return true, nil
		}
	}
	return false, nil
}

// realBd is the extract's bd seam over the runner: bd in dir, its stdout, and
// the error of any failure.
func realBd(ctx context.Context, r RunnerDir) BdRun {
	return func(dir string, args []string) ([]byte, error) {
		return run(ctx, r, dir, append([]string{"bd"}, args...), runTimeout)
	}
}

// BdGatewayCheck decides whether the extract's bd can reach its gateway. It is
// injected by the caller that owns the host's bd (internal/cmd), so this package
// does not depend on the forwarder: it returns the refusal the check gives and
// nothing else. getenv reads the environment the extract runs in. A refusal
// stops the extract before it runs a command, so no empty estimates are written
// (gt-g8oimf).
type BdGatewayCheck func(getenv func(string) string) error

// errNoBdGatewayDecision refuses a RealEnvOptions that leaves BdGateway unset:
// the check is a decision the caller makes, not a silent skip.
var errNoBdGatewayDecision = errors.New("real env: RealEnvOptions.BdGateway is unset; pass a check or BdGatewayNone")

// BdGatewayNone is the explicit opt-out from the gateway check, which RealEnv
// and the daily analysis refuse to leave nil.
func BdGatewayNone(func(string) string) error { return nil }

// rigRepo is the path of a rig's bare repository.
func rigRepo(town, rig string) string {
	return filepath.Join(town, rig, ".repo.git")
}

// realOMHistory is each registered rig's .om.json history, oldest first. A rig
// whose log cannot be read is left out of the history and named in unreadable
// as om:<rig>, while the other rigs are still read: a registered rig may have
// no origin/main, and a rig with no history never passes for one whose
// threshold never moved. When the log fails for every rig in rigs, it returns
// an error naming the om history. A malformed history line is still an error.
func realOMHistory(ctx context.Context, r RunnerDir, town string, rigs []string) (map[string][]OMCommit, []string, error) {
	out := make(map[string][]OMCommit, len(rigs))
	var unreadable []string
	var firstErr error
	for _, rig := range rigs {
		gitDir := rigRepo(town, rig)
		log, err := run(ctx, r, "", []string{"git", "--git-dir", gitDir, "log", "--reverse",
			"--format=%cI %H", "origin/main", "--", ".om.json"}, gitTimeout)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			unreadable = append(unreadable, "om:"+rig)
			continue
		}
		commits := make([]OMCommit, 0)
		for _, line := range pySplitLines(string(log)) {
			fields := strings.Fields(line)
			if len(fields) != 2 {
				return nil, nil, fmt.Errorf("%s: om history line %q is not a time and a commit", rig, line)
			}
			text, err := run(ctx, r, "", []string{"git", "--git-dir", gitDir, "show", fields[1] + ":.om.json"}, gitTimeout)
			if err != nil {
				// A show that fails contributes an empty read, which
				// means the commit names no threshold, and OMEras skips it.
				text = nil
			}
			commits = append(commits, OMCommit{At: fields[0], Text: string(text)})
		}
		out[rig] = commits
	}
	if len(rigs) > 0 && len(unreadable) == len(rigs) {
		return nil, nil, fmt.Errorf("om history: no rig could be read: %w", firstErr)
	}
	return out, unreadable, nil
}

// realUsageFiles is real_env's usage map: each bead's *.work.json, named by the
// file minus its suffix. A file that does not decode, or whose value is
// falsy (see pyTruthy), is left out, so the footer does not count it.
func realUsageFiles(files RealFiles, dir string) (map[string]UsageFile, error) {
	const suffix = ".work.json"
	out := map[string]UsageFile{}
	names, err := listDirNames(files, dir)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if !strings.HasSuffix(name, suffix) {
			continue
		}
		file, ok := readJSONTruthy[UsageFile](files, filepath.Join(dir, name))
		if !ok {
			continue
		}
		out[strings.TrimSuffix(name, suffix)] = file
	}
	return out, nil
}

// realOverrunStates is real_env's overrun map: each bead's guard state file,
// named by the file minus its suffix.
func realOverrunStates(files RealFiles, dir string) (map[string]OverrunState, error) {
	const suffix = ".json"
	out := map[string]OverrunState{}
	names, err := listDirNames(files, dir)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if !strings.HasSuffix(name, suffix) {
			continue
		}
		state, ok := readJSONTruthy[OverrunState](files, filepath.Join(dir, name))
		if !ok {
			continue
		}
		out[strings.TrimSuffix(name, suffix)] = state
	}
	return out, nil
}

// run is _run: argv at low priority, its stdout, or an error on any failure or
// on the timeout.
func run(ctx context.Context, r RunnerDir, dir string, argv []string, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return r(ctx, dir, append([]string{"nice", "-n", "15"}, argv...))
}

// townRoot is _town: the town named, else the environment's, else the workspace
// root, else home/gt. It keeps the named town and TOWN_METRICS_TOWN as the two
// first overrides and Home/gt as the last, and consults the workspace between
// them so a step run from inside a town, or in the pod whose session sets
// GT_TOWN_ROOT, reads that town instead of the home directory's (gt-kjm3g8).
// A finder that fails for any reason other than workspace.ErrNotFound stops the
// wiring: a lookup that could not run is not a town that was never found. A
// finder that returns no root and no error is refused too, so a broken finder
// never quietly takes the Home/gt fallback.
func townRoot(town, fromEnv, home string, findWorkspace func() (string, error)) (string, error) {
	if town != "" {
		return town, nil
	}
	if fromEnv != "" {
		return fromEnv, nil
	}
	if findWorkspace != nil {
		root, err := findWorkspace()
		if err != nil && !errors.Is(err, workspace.ErrNotFound) {
			return "", fmt.Errorf("workspace root: %w", err)
		}
		if err == nil {
			if root == "" {
				return "", errors.New("workspace root: the finder returned no root and no error")
			}
			return root, nil
		}
	}
	return filepath.Join(home, "gt"), nil
}

// docsDir is _docs_dir: the directory named, else the environment's, else
// town/.runtime/metrics-docs, where the digest and regime-events.json live
// beside the town's other metrics state. town is the root townRoot resolved.
func docsDir(docs, fromEnv, town string) string {
	if docs != "" {
		return docs
	}
	if fromEnv != "" {
		return fromEnv
	}
	return filepath.Join(town, ".runtime", "metrics-docs")
}

// homeDir is the home directory townRoot, docsDir and the bead listing join
// to: the one named, else find's.
func homeDir(home string, find func() (string, error)) (string, error) {
	if home != "" {
		return home, nil
	}
	if find == nil {
		find = os.UserHomeDir
	}
	return find()
}

// readLines reads a file as its non-empty lines.
func readLines(files RealFiles, path string) ([]string, error) {
	data, err := files.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return pySplitLines(string(data)), nil
}

// listDirNames lists a directory's entry names in name order, which is the
// order os.ReadDir returns. The seam reports a path that holds no directory as
// no entries, and a directory that cannot be listed is an error rather than an
// empty one.
func listDirNames(files RealFiles, dir string) ([]string, error) {
	entries, err := files.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name)
	}
	return names, nil
}

// readCache decodes one cache file into T. A town with no cache yet reads as an
// empty one, the zero T, so a first run costs what it costs; a cache file that
// is there and does not decode is an error, because a corrupt cache read as
// empty is a first run again on every later run, silently.
func readCache[T any](files RealFiles, path string) (T, error) {
	var value T
	data, err := files.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return value, nil
	}
	if err != nil {
		return value, fmt.Errorf("%s: %w", path, err)
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return value, fmt.Errorf("%s: %w", path, err)
	}
	return value, nil
}

// readJSONTruthy decodes path into T and reports true. It reports false, and
// leaves value zero, when the file cannot be read or decoded, or when its value
// is falsy (see pyTruthy).
func readJSONTruthy[T any](files RealFiles, path string) (T, bool) {
	var value T
	data, err := files.ReadFile(path)
	if err != nil {
		return value, false
	}
	var probe any
	if err := json.Unmarshal(data, &probe); err != nil {
		return value, false
	}
	if !pyTruthy(probe) {
		return value, false
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return value, false
	}
	return value, true
}

// pyTruthy is the truth of a decoded JSON value, where null,
// false, zero, the empty string and an empty list or object are all false.
func pyTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// diffStatDoc is one diffstats.json entry, in the cache file's field names.
type diffStatDoc struct {
	LinesAdded     int     `json:"lines_added"`
	LinesDeleted   int     `json:"lines_deleted"`
	FilesTouched   int     `json:"files_touched"`
	FileEntropy    float64 `json:"file_entropy"`
	PackageEntropy float64 `json:"package_entropy"`
}

// diffCacheFromDocs keys each cached stat by the rig and commit its
// "rig:commit" key names. A key with no colon names no commit and is dropped.
func diffCacheFromDocs(docs map[string]diffStatDoc) DiffCache {
	cache := make(DiffCache, len(docs))
	for key, doc := range docs {
		rig, commit, ok := strings.Cut(key, ":")
		if !ok {
			continue
		}
		cache[DiffKey{Rig: rig, Commit: commit}] = DiffStat{
			LinesAdded:     doc.LinesAdded,
			LinesDeleted:   doc.LinesDeleted,
			FilesTouched:   doc.FilesTouched,
			FileEntropy:    doc.FileEntropy,
			PackageEntropy: doc.PackageEntropy,
		}
	}
	return cache
}

// diffDocsFromCache is diffstats.json's shape for a cache, in the key form
// diffCacheFromDocs reads back.
func diffDocsFromCache(cache DiffCache) map[string]diffStatDoc {
	docs := make(map[string]diffStatDoc, len(cache))
	for key, stat := range cache {
		docs[key.Rig+":"+key.Commit] = diffStatDoc{
			LinesAdded:     stat.LinesAdded,
			LinesDeleted:   stat.LinesDeleted,
			FilesTouched:   stat.FilesTouched,
			FileEntropy:    stat.FileEntropy,
			PackageEntropy: stat.PackageEntropy,
		}
	}
	return docs
}

// SaveCaches is save_caches: it writes the handoff, diff and estimate caches
// into the town's runtime so the next run reads each bead, commit and closed
// bead's estimate once, making the cache directory RealEnv now only reads from.
// town is the root RealEnv resolved; an empty one is an error, because a cache
// written under the wrong town is invisible to every later run.
func SaveCaches(env ExtractEnv, town string) error {
	if town == "" {
		return errors.New("save caches: town is unset")
	}
	diffs, ok := env.Diffs.(*GitDiffSource)
	if !ok || diffs == nil {
		return errors.New("save caches: the env's diff source keeps no cache to save")
	}
	handoff := env.HandoffCache
	if handoff == nil {
		handoff = map[string]int{}
	}
	estimates := env.EstimateCache
	if estimates == nil {
		estimates = map[string]string{}
	}
	cacheDir := filepath.Join(town, ".runtime", "metrics", "cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return fmt.Errorf("save caches: %w", err)
	}
	for _, file := range []struct {
		name  string
		value any
	}{
		{handoffCacheName, handoff},
		{diffstatsCacheName, diffDocsFromCache(diffs.Cache)},
		{estimateCacheName, estimates},
	} {
		if err := saveCacheFile(cacheDir, file.name, file.value); err != nil {
			return err
		}
	}
	return nil
}

// saveCacheFile writes one cache into dir through a temporary file, so a run
// interrupted mid-write leaves the previous cache whole.
func saveCacheFile(dir, name string, value any) error {
	if err := writeAtomic(dir, name, func(w io.Writer) error { return writeJSON(w, name, value) }); err != nil {
		return fmt.Errorf("save caches: %s: %w", name, err)
	}
	return nil
}
