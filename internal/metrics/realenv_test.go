package metrics

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/workspace"
)

// sameStat reports whether two diff stats match, their floats within 1e-9.
func sameStat(a, b DiffStat) bool {
	return a.LinesAdded == b.LinesAdded && a.LinesDeleted == b.LinesDeleted && a.FilesTouched == b.FilesTouched &&
		math.Abs(a.FileEntropy-b.FileEntropy) < 1e-9 && math.Abs(a.PackageEntropy-b.PackageEntropy) < 1e-9
}

// The cases below wire the extract to a fixture town under t.TempDir() and
// answer every git and bd command from a script, so no case reads ~/gt or
// starts a process.

// realCall is one command the wiring ran.
type realCall struct {
	dir  string
	argv []string
}

// noEnv answers no environment variable, so a case that names no setting reads
// no host one: a session's CLAUDE_CONFIG_DIR would otherwise steer the claude
// workspace, and TOWN_METRICS_TOWN the town.
func noEnv(string) string { return "" }

// realRunner answers each command with answer and records every call.
type realRunner struct {
	calls  []realCall
	answer func(dir string, argv []string) ([]byte, error)
}

// run is the RunnerDir the wiring takes.
func (r *realRunner) run(_ context.Context, dir string, argv []string) ([]byte, error) {
	r.calls = append(r.calls, realCall{dir: dir, argv: append([]string(nil), argv...)})
	return r.answer(dir, argv)
}

// realFixture is the ported cases' town: the registry holds gastown and devops;
// gastown has a ledger with a blank line and an .om.json history of two commits,
// one of which git show fails on; gt-a has a usage file and an overrun stop;
// both caches hold one entry. devops has no ledger and no history.
func realFixture(t *testing.T) (town, home string) {
	t.Helper()
	town, home = t.TempDir(), t.TempDir()
	townFile(t, town, "mayor/rigs.json", `{"version":1,"rigs":{"gastown":{},"devops":{}}}`)
	townFile(t, town, ".runtime/landings/gastown.jsonl", `{"bead":"gt-a"}`+"\n\n"+`{"bead":"gt-b"}`+"\n")
	townFile(t, town, ".runtime/landings/reviews.jsonl", `{"bead":"gt-a"}`+"\n")
	townFile(t, town, ".runtime/usage/beads/gt-a.work.json",
		`{"models":{"m":{"calls":2}},"seat":"s","end":"2026-10-01T00:00:00Z","sessions":[{},{}]}`)
	townFile(t, town, ".runtime/usage/beads/gt-b.work.json", `{}`)
	townFile(t, town, ".runtime/usage/beads/README", "not a usage file")
	townFile(t, town, ".runtime/overrun-guard/gt-a.json", `{"stop_began_at":"2026-10-01T00:00:00Z"}`)
	townFile(t, town, ".runtime/overrun-guard/gt-b.json", `{}`)
	townFile(t, town, ".runtime/metrics/cache/handoff_bytes.json", `{"gt-a":120}`)
	townFile(t, town, ".runtime/metrics/cache/diffstats.json",
		`{"gastown:abc1234":{"lines_added":3,"lines_deleted":1,"files_touched":2,"file_entropy":1.5,"package_entropy":1}}`)
	return town, home
}

// townFile writes one file of the fixture town, making its directory.
func townFile(t *testing.T, town, rel, content string) {
	t.Helper()
	path := filepath.Join(town, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("make %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// realGit answers the fixture's git and bd commands: gastown's history is two
// commits, the second of whose .om.json git show cannot read; every other rig
// has none, and bd lists nothing.
func realGit(town string) func(string, []string) ([]byte, error) {
	return func(_ string, argv []string) ([]byte, error) {
		if len(argv) < 4 {
			return nil, nil
		}
		if argv[3] == "bd" {
			return []byte("[]"), nil
		}
		if len(argv) < 8 || argv[3] != "git" {
			return nil, nil
		}
		switch {
		case argv[6] == "log" && argv[5] == rigRepo(town, "gastown"):
			return []byte("2026-09-01T00:00:00Z aaa1111\n2026-10-01T00:00:00Z bbb2222\n"), nil
		case argv[6] == "log":
			return nil, nil
		case argv[7] == "bbb2222:.om.json":
			return nil, errors.New("unknown revision")
		}
		return []byte(`{"threshold": 0.7}`), nil
	}
}

// realWired builds the fixture town's real environment.
func realWired(t *testing.T, today string) (real RealTown, town, home string, runner *realRunner) {
	t.Helper()
	town, home = realFixture(t)
	runner = &realRunner{answer: realGit(town)}
	real, err := RealEnv(context.Background(), RealEnvOptions{
		Today: today, Town: town, DocsDir: filepath.Join(home, "docs"), Home: home, Getenv: noEnv, Run: runner.run,
		BdGateway: BdGatewayNone,
	})
	if err != nil {
		t.Fatalf("RealEnv: %v", err)
	}
	return real, town, home, runner
}

// claudeExtract runs the extract over the wiring's env and returns its footer.
func claudeExtract(t *testing.T, real RealTown) Footer {
	t.Helper()
	env := real.Extract
	env.OutDir = t.TempDir()
	res, err := Extract(context.Background(), env)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	return res.Footer
}

// footerSource reports whether pairs holds an entry whose source is source.
func footerSource(pairs [][]string, source string) bool {
	return slices.ContainsFunc(pairs, func(pair []string) bool { return len(pair) > 0 && pair[0] == source })
}

// claudeRouteTable is the pod's route entry for the claude beads workspace: the
// path relative to the town root and the prefix, as routes.jsonl holds it.
const claudeRouteTable = `{"path":"claude-beads","prefix":"claude-"}` + "\n"

// routeFiles answers the town's routes.jsonl and the routed workspace's
// directory listing from the case, so a claude-source test names the route and
// the workspace without writing either to disk. Every other path reads the
// fixture town.
func routeFiles(routesPath, routes, dir string, entries []DirEntry) RealFiles {
	return RealFiles{
		ReadFile: func(path string) ([]byte, error) {
			if path == routesPath {
				return []byte(routes), nil
			}
			return os.ReadFile(path)
		},
		ReadDir: func(path string) ([]DirEntry, error) {
			if path == dir {
				return entries, nil
			}
			return hostDir(path)
		},
	}
}

// namesClaude reports whether entries names the claude source at dir: the
// wiring's claude entry, or a bd listing of that directory.
func namesClaude(entries []string, dir string) bool {
	return slices.Contains(entries, claudeSourceName+":"+dir) || slices.Contains(entries, "bd:"+dir)
}

// bdListsBeads reports whether argv is the bd list the wiring runs: bd, then
// list, under nice. Matching the whole shape keeps a command that merely
// mentions bd or list from answering for the claude workspace's listing.
func bdListsBeads(argv []string) bool {
	return len(argv) > 4 && argv[0] == "nice" && argv[1] == "-n" && argv[2] == "15" &&
		argv[3] == "bd" && argv[4] == "list"
}

// TestRealEnvClaudeRoute: the claude beads workspace is the one the town's route
// table names, read through bd like any other beads directory. The pod's home
// holds no beads database, so the footer names the routed path, never the home
// directory (gt-7et6ab).
func TestRealEnvClaudeRoute(t *testing.T) {
	t.Parallel()
	t.Run("the routed workspace answers and nothing names claude", func(t *testing.T) {
		t.Parallel()
		town, home := realFixture(t)
		claudeDir := filepath.Join(town, "claude-beads")
		files := routeFiles(filepath.Join(town, ".beads", "routes.jsonl"), claudeRouteTable, claudeDir,
			[]DirEntry{{Name: ".beads", IsDir: true}})
		// The workspace lists one bead no rig holds, so the footer shows the
		// source was read rather than that bd happened to succeed.
		bd := realGit(town)
		runner := &realRunner{answer: func(dir string, argv []string) ([]byte, error) {
			if dir == claudeDir && bdListsBeads(argv) {
				return []byte(`[{"id":"claude-a","created_at":"2026-10-12T00:00:00Z","issue_type":"task"}]`), nil
			}
			return bd(dir, argv)
		}}
		real, err := RealEnv(context.Background(), RealEnvOptions{
			Today: "smoke", Town: town, DocsDir: t.TempDir(), Home: home, Getenv: noEnv, Files: files, Run: runner.run,
			BdGateway: BdGatewayNone,
		})
		if err != nil {
			t.Fatalf("RealEnv: %v", err)
		}
		if !slices.Contains(real.Extract.BeadDirs, claudeDir) {
			t.Errorf("BeadDirs = %q, want the routed workspace %q", real.Extract.BeadDirs, claudeDir)
		}
		if namesClaude(real.Extract.Unreadable, claudeDir) {
			t.Errorf("Unreadable = %q, want no claude entry: the routed workspace answered", real.Extract.Unreadable)
		}
		footer := claudeExtract(t, real)
		if namesClaude(footer.SourcesUnreadable, claudeDir) {
			t.Errorf("sources_unreadable = %q, want no claude entry: the routed workspace answered", footer.SourcesUnreadable)
		}
		if got := footer.RowsRead["beads"]; got != 1 {
			t.Errorf("rows_read[beads] = %d, want the workspace's own bead", got)
		}
		listed := slices.ContainsFunc(runner.calls, func(c realCall) bool {
			return c.dir == claudeDir && bdListsBeads(c.argv)
		})
		if !listed {
			t.Errorf("no bd list ran in the routed workspace: %q", runner.calls)
		}
	})
	t.Run("a routed workspace holding no beads database is named by its path", func(t *testing.T) {
		t.Parallel()
		town, home := realFixture(t)
		claudeDir := filepath.Join(town, "claude-beads")
		files := routeFiles(filepath.Join(town, ".beads", "routes.jsonl"), claudeRouteTable, claudeDir,
			[]DirEntry{{Name: "README", IsDir: false}})
		runner := &realRunner{answer: realGit(town)}
		real, err := RealEnv(context.Background(), RealEnvOptions{
			Today: "smoke", Town: town, DocsDir: t.TempDir(), Home: home, Getenv: noEnv, Files: files, Run: runner.run,
			BdGateway: BdGatewayNone,
		})
		if err != nil {
			t.Fatalf("RealEnv: %v", err)
		}
		if slices.Contains(real.Extract.BeadDirs, claudeDir) {
			t.Errorf("BeadDirs = %q, want no routed workspace: the dir holds no beads database", real.Extract.BeadDirs)
		}
		if !slices.Contains(real.Extract.Unreadable, claudeSourceName+":"+claudeDir) {
			t.Errorf("Unreadable = %q, want the routed workspace named by its path", real.Extract.Unreadable)
		}
		if homeClaude := claudeSourceName + ":" + filepath.Join(home, ".claude"); slices.Contains(real.Extract.Unreadable, homeClaude) {
			t.Errorf("Unreadable = %q, want the home directory's .claude not named", real.Extract.Unreadable)
		}
		footer := claudeExtract(t, real)
		if !slices.Contains(footer.SourcesUnreadable, claudeSourceName+":"+claudeDir) {
			t.Errorf("sources_unreadable = %q, want the routed workspace named by its path", footer.SourcesUnreadable)
		}
		if homeClaude := claudeSourceName + ":" + filepath.Join(home, ".claude"); slices.Contains(footer.SourcesUnreadable, homeClaude) {
			t.Errorf("sources_unreadable = %q, want the home directory's .claude not named", footer.SourcesUnreadable)
		}
		ran := slices.ContainsFunc(runner.calls, func(c realCall) bool { return c.dir == claudeDir })
		if ran {
			t.Errorf("a bd command ran in a workspace holding no beads database: %q", runner.calls)
		}
	})
	t.Run("a bd listing that fails names the routed path, not the home", func(t *testing.T) {
		t.Parallel()
		town, home := realFixture(t)
		claudeDir := filepath.Join(town, "claude-beads")
		files := routeFiles(filepath.Join(town, ".beads", "routes.jsonl"), claudeRouteTable, claudeDir,
			[]DirEntry{{Name: ".beads", IsDir: true}})
		bd := realGit(town)
		runner := &realRunner{answer: func(dir string, argv []string) ([]byte, error) {
			if dir == claudeDir && bdListsBeads(argv) {
				return nil, errors.New("no such database")
			}
			return bd(dir, argv)
		}}
		real, err := RealEnv(context.Background(), RealEnvOptions{
			Today: "smoke", Town: town, DocsDir: t.TempDir(), Home: home, Getenv: noEnv, Files: files, Run: runner.run,
			BdGateway: BdGatewayNone,
		})
		if err != nil {
			t.Fatalf("RealEnv: %v", err)
		}
		footer := claudeExtract(t, real)
		if !slices.Contains(footer.SourcesUnreadable, "bd:"+claudeDir) {
			t.Errorf("sources_unreadable = %q, want the failed listing named by the routed path", footer.SourcesUnreadable)
		}
		if !footerSource(footer.Gaps, "bd:"+claudeDir) {
			t.Errorf("gaps = %v, want the failed listing's gap for the routed path", footer.Gaps)
		}
		if homeClaude := claudeSourceName + ":" + filepath.Join(home, ".claude"); slices.Contains(footer.SourcesUnreadable, homeClaude) {
			t.Errorf("sources_unreadable = %q, want the home directory's .claude not named", footer.SourcesUnreadable)
		}
	})
	t.Run("a route table naming no claude workspace names the table", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			files func(town string) RealFiles
		}{
			{"no route table", func(string) RealFiles { return RealFiles{} }},
			{"a route table without a claude entry", func(town string) RealFiles {
				return routeFiles(filepath.Join(town, ".beads", "routes.jsonl"),
					`{"path":"gastown/mayor/rig","prefix":"gt-"}`+"\n", "", nil)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				town, home := realFixture(t)
				routesPath := filepath.Join(town, ".beads", beads.RoutesFileName)
				runner := &realRunner{answer: realGit(town)}
				real, err := RealEnv(context.Background(), RealEnvOptions{
					Today: "smoke", Town: town, DocsDir: t.TempDir(), Home: home, Getenv: noEnv,
					Files: tc.files(town), Run: runner.run, BdGateway: BdGatewayNone,
				})
				if err != nil {
					t.Fatalf("RealEnv: %v", err)
				}
				// A table that names no claude workspace is a source the wiring
				// never read, so the footer names the table rather than leaving
				// the footer looking like a town with nothing to read.
				if !slices.Contains(real.Extract.Unreadable, claudeSourceName+":"+routesPath) {
					t.Errorf("Unreadable = %q, want the route table named", real.Extract.Unreadable)
				}
				footer := claudeExtract(t, real)
				if !slices.Contains(footer.SourcesUnreadable, claudeSourceName+":"+routesPath) {
					t.Errorf("sources_unreadable = %q, want the route table named", footer.SourcesUnreadable)
				}
				if homeClaude := claudeSourceName + ":" + filepath.Join(home, ".claude"); slices.Contains(footer.SourcesUnreadable, homeClaude) {
					t.Errorf("sources_unreadable = %q, want the home directory's .claude not named", footer.SourcesUnreadable)
				}
			})
		}
	})
	t.Run("a route path outside the town refuses the wiring", func(t *testing.T) {
		t.Parallel()
		town, home := realFixture(t)
		files := routeFiles(filepath.Join(town, ".beads", "routes.jsonl"),
			`{"path":"../outside","prefix":"claude-"}`+"\n", "", nil)
		runner := &realRunner{answer: realGit(town)}
		_, err := RealEnv(context.Background(), RealEnvOptions{
			Today: "smoke", Town: town, DocsDir: t.TempDir(), Home: home, Getenv: noEnv, Files: files, Run: runner.run,
			BdGateway: BdGatewayNone,
		})
		if err == nil || !strings.Contains(err.Error(), "claude route") || !strings.Contains(err.Error(), "outside the town root") {
			t.Errorf("RealEnv error = %v, want the escaping route path refused", err)
		}
	})
	t.Run("a route table it cannot read refuses the wiring", func(t *testing.T) {
		t.Parallel()
		town, home := realFixture(t)
		routesPath := filepath.Join(town, ".beads", "routes.jsonl")
		files := RealFiles{
			ReadFile: func(path string) ([]byte, error) {
				if path == routesPath {
					return nil, errors.New("permission denied")
				}
				return os.ReadFile(path)
			},
			ReadDir: func(dir string) ([]DirEntry, error) { return hostDir(dir) },
		}
		runner := &realRunner{answer: realGit(town)}
		_, err := RealEnv(context.Background(), RealEnvOptions{
			Today: "smoke", Town: town, DocsDir: t.TempDir(), Home: home, Getenv: noEnv, Files: files, Run: runner.run,
			BdGateway: BdGatewayNone,
		})
		if err == nil || !strings.Contains(err.Error(), "claude route") || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("RealEnv error = %v, want the unreadable route table refused", err)
		}
	})
	t.Run("a malformed route line refuses the wiring", func(t *testing.T) {
		t.Parallel()
		town, home := realFixture(t)
		files := routeFiles(filepath.Join(town, ".beads", "routes.jsonl"), `{"path":"claude-beads"`, filepath.Join(town, "claude-beads"), nil)
		runner := &realRunner{answer: realGit(town)}
		_, err := RealEnv(context.Background(), RealEnvOptions{
			Today: "smoke", Town: town, DocsDir: t.TempDir(), Home: home, Getenv: noEnv, Files: files, Run: runner.run,
			BdGateway: BdGatewayNone,
		})
		if err == nil || !strings.Contains(err.Error(), "claude route") {
			t.Errorf("RealEnv error = %v, want the malformed route refused", err)
		}
	})
	t.Run("a workspace it cannot list refuses the wiring", func(t *testing.T) {
		t.Parallel()
		town, home := realFixture(t)
		routesPath := filepath.Join(town, ".beads", "routes.jsonl")
		claudeDir := filepath.Join(town, "claude-beads")
		files := RealFiles{
			ReadFile: func(path string) ([]byte, error) {
				if path == routesPath {
					return []byte(claudeRouteTable), nil
				}
				return os.ReadFile(path)
			},
			ReadDir: func(dir string) ([]DirEntry, error) {
				if dir == claudeDir {
					return nil, errors.New("permission denied")
				}
				return hostDir(dir)
			},
		}
		runner := &realRunner{answer: realGit(town)}
		_, err := RealEnv(context.Background(), RealEnvOptions{
			Today: "smoke", Town: town, DocsDir: t.TempDir(), Home: home, Getenv: noEnv, Files: files, Run: runner.run,
			BdGateway: BdGatewayNone,
		})
		if err == nil || !strings.Contains(err.Error(), "claude workspace") || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("RealEnv error = %v, want the unreadable workspace refused", err)
		}
	})
}

func TestRealEnvReadsTheTown(t *testing.T) {
	t.Parallel()
	real, town, home, runner := realWired(t, "smoke")
	if real.Town != town {
		t.Errorf("Town = %q, want %q", real.Town, town)
	}
	if got, want := real.DocsDir, filepath.Join(home, "docs"); got != want {
		t.Errorf("DocsDir = %q, want the argument's %q", got, want)
	}
	if got, want := real.Extract.OutDir, filepath.Join(town, ".runtime", "metrics", "smoke"); got != want {
		t.Errorf("OutDir = %q, want %q", got, want)
	}
	if real.Extract.Today != "smoke" {
		t.Errorf("Today = %q, want smoke", real.Extract.Today)
	}
	if got, want := real.Extract.LedgerLines["gastown"], []string{`{"bead":"gt-a"}`, `{"bead":"gt-b"}`}; !reflect.DeepEqual(got, want) {
		t.Errorf("gastown ledger = %q, want %q", got, want)
	}
	if len(real.Extract.LedgerLines) != 1 {
		t.Errorf("ledger holds %d rigs, want only gastown: %v", len(real.Extract.LedgerLines), real.Extract.LedgerLines)
	}
	wantUnreadable := []string{"ledger:devops", claudeSourceName + ":" + filepath.Join(town, ".beads", beads.RoutesFileName)}
	if !reflect.DeepEqual(real.Extract.Unreadable, wantUnreadable) {
		t.Errorf("Unreadable = %v, want %v", real.Extract.Unreadable, wantUnreadable)
	}
	if got, want := real.Extract.ReviewLines, []string{`{"bead":"gt-a"}`}; !reflect.DeepEqual(got, want) {
		t.Errorf("ReviewLines = %q, want %q", got, want)
	}
	usage, ok := real.Extract.UsageFiles["gt-a"]
	if !ok || len(real.Extract.UsageFiles) != 1 {
		t.Fatalf("UsageFiles = %v, want only gt-a: the empty file and the other suffix are not usage", real.Extract.UsageFiles)
	}
	if usage.Models["m"].Calls != 2 || len(usage.Sessions) != 2 {
		t.Errorf("gt-a usage = %+v, want two calls and two sessions", usage)
	}
	if got, want := real.Extract.OverrunStates, map[string]OverrunState{
		"gt-a": {StopBeganAt: "2026-10-01T00:00:00Z"},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("OverrunStates = %v, want only gt-a's stop", got)
	}
	if got, want := real.Extract.OMCommits["gastown"], []OMCommit{
		{At: "2026-09-01T00:00:00Z", Text: `{"threshold": 0.7}`},
		{At: "2026-10-01T00:00:00Z", Text: ""},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("gastown OMCommits = %+v, want %+v", got, want)
	}
	if len(real.Extract.HandoffCache) != 1 || real.Extract.HandoffCache["gt-a"] != 120 {
		t.Errorf("HandoffCache = %v, want the cached gt-a", real.Extract.HandoffCache)
	}
	if want := map[string]string{"hq": "hq", "claude": "claude", "gastown": "gastown", "devops": "devops"}; !reflect.DeepEqual(real.Extract.PrefixToRig, want) {
		t.Errorf("PrefixToRig = %v, want %v", real.Extract.PrefixToRig, want)
	}
	wantDirs := []string{filepath.Join(town, "devops"), filepath.Join(town, "gastown"), town}
	if !reflect.DeepEqual(real.Extract.BeadDirs, wantDirs) {
		t.Errorf("BeadDirs = %q, want %q", real.Extract.BeadDirs, wantDirs)
	}

	// The cached diff is answered from the cache file, so reading it runs
	// nothing: a command here means the cache was not used.
	runner.answer = func(string, []string) ([]byte, error) {
		t.Error("a cached commit's stat ran a command")
		return nil, errors.New("unexpected command")
	}
	stat, err := real.Extract.Diffs.Stats(context.Background(), "gastown", "abc1234")
	if err != nil {
		t.Fatalf("Stats from the cache: %v", err)
	}
	if want := (DiffStat{LinesAdded: 3, LinesDeleted: 1, FilesTouched: 2, FileEntropy: 1.5, PackageEntropy: 1}); !sameStat(stat, want) {
		t.Errorf("cached stat = %+v, want %+v", stat, want)
	}
}

func TestRealEnvLivesWithNoSourceFiles(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	runner := &realRunner{answer: func(string, []string) ([]byte, error) { return nil, nil }}
	real, err := RealEnv(context.Background(), RealEnvOptions{
		Today: "smoke", Town: town, DocsDir: t.TempDir(), Home: t.TempDir(), Getenv: noEnv, Run: runner.run,
		BdGateway: BdGatewayNone,
	})
	if err != nil {
		t.Fatalf("RealEnv: %v", err)
	}
	if len(real.Extract.LedgerLines) != 0 || len(real.Extract.UsageFiles) != 0 || len(real.Extract.OverrunStates) != 0 {
		t.Errorf("a town with no sources read %d ledgers, %d usage files and %d overrun states",
			len(real.Extract.LedgerLines), len(real.Extract.UsageFiles), len(real.Extract.OverrunStates))
	}
	// The missing reviews, the route table a town with no claude route leaves the
	// claude workspace unread from, and the registry file.
	if want := 3; len(real.Extract.Unreadable) != want {
		t.Errorf("Unreadable = %v, want reviews, claude route and registry", real.Extract.Unreadable)
	}
	if !slices.Contains(real.Extract.Unreadable, "rigs:"+filepath.Join(town, "mayor", "town.json")) {
		t.Errorf("Unreadable = %q, want rigs: and the town file named", real.Extract.Unreadable)
	}
	if want := map[string]string{"hq": "hq", "claude": "claude"}; !reflect.DeepEqual(real.Extract.PrefixToRig, want) {
		t.Errorf("PrefixToRig = %v, want %v with no registry", real.Extract.PrefixToRig, want)
	}
}

// TestRealEnvPrefixMapFromTheRegistry: the prefix map comes from the town
// registry, including a rig no code names, and a registry that does not parse
// refuses the wiring naming the file.
func TestRealEnvPrefixMapFromTheRegistry(t *testing.T) {
	t.Parallel()
	rigsPath := filepath.Join(townOfSeam, "mayor", "rigs.json")
	townPath := filepath.Join(townOfSeam, "mayor", "town.json")
	t.Run("a registered rig is mapped beside hq and claude", func(t *testing.T) {
		t.Parallel()
		real, err := seamWired(t, seamFiles{files: map[string]string{
			rigsPath: `{"version":1,"rigs":{"zephyr":{"beads":{"prefix":"zp-"}}}}`,
		}})
		if err != nil {
			t.Fatalf("RealEnv: %v", err)
		}
		want := map[string]string{"hq": "hq", "claude": "claude", "zp": "zephyr"}
		if !reflect.DeepEqual(real.Extract.PrefixToRig, want) {
			t.Errorf("PrefixToRig = %v, want %v", real.Extract.PrefixToRig, want)
		}
	})
	t.Run("a registry that does not parse refuses the wiring naming it", func(t *testing.T) {
		t.Parallel()
		_, err := seamWired(t, seamFiles{files: map[string]string{rigsPath: `{"rigs":`}})
		if err == nil || !strings.Contains(err.Error(), rigsPath) {
			t.Errorf("RealEnv error = %v, want the malformed registry %s named", err, rigsPath)
		}
	})
	t.Run("a town file with no registry section is an unregistered town", func(t *testing.T) {
		t.Parallel()
		real, err := seamWired(t, seamFiles{
			files: map[string]string{townPath: `{}`},
			errs:  map[string]error{rigsPath: fs.ErrNotExist},
		})
		if err != nil {
			t.Fatalf("RealEnv: %v", err)
		}
		if !slices.Contains(real.Extract.Unreadable, "rigs:"+townPath) {
			t.Errorf("Unreadable = %q, want rigs: and the town file %s named", real.Extract.Unreadable, townPath)
		}
		if want := map[string]string{"hq": "hq", "claude": "claude"}; !reflect.DeepEqual(real.Extract.PrefixToRig, want) {
			t.Errorf("PrefixToRig = %v, want %v with no registry", real.Extract.PrefixToRig, want)
		}
	})
	t.Run("an unreadable rigs file refuses the wiring naming it", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			files map[string]string
		}{
			{name: "town file absent", files: map[string]string{}},
			{name: "town file with no registry", files: map[string]string{townPath: `{}`}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				_, err := seamWired(t, seamFiles{files: tc.files, errs: map[string]error{rigsPath: fs.ErrPermission}})
				if err == nil || !strings.Contains(err.Error(), rigsPath) {
					t.Errorf("RealEnv error = %v, want the unreadable rigs file %s named", err, rigsPath)
				}
			})
		}
	})
}

// TestRealEnvReadsTheRegisteredRigs: registry rigs drive ledgers, bead directories, om history and Unreadable.
func TestRealEnvReadsTheRegisteredRigs(t *testing.T) {
	t.Parallel()
	rigsPath := filepath.Join(townOfSeam, "mayor", "rigs.json")
	zephyrLedger := filepath.Join(townOfSeam, ".runtime", "landings", "zephyr.jsonl")
	zephyrRepo := rigRepo(townOfSeam, "zephyr")
	files := seamFiles{files: map[string]string{
		rigsPath:     `{"version":1,"rigs":{"zephyr":{"parked":{"by":"the operator","reason":"test"}},"spruce":{}}}`,
		zephyrLedger: `{"bead":"zp-a"}` + "\n",
	}}
	runner := &realRunner{answer: func(_ string, argv []string) ([]byte, error) {
		if len(argv) > 7 && argv[5] == zephyrRepo && argv[6] == "log" {
			return []byte("2026-09-01T00:00:00Z aaa1111\n"), nil
		}
		if len(argv) > 7 && argv[5] == zephyrRepo && argv[7] == "aaa1111:.om.json" {
			return []byte(`{"threshold": 0.6}`), nil
		}
		return nil, nil
	}}
	real, err := RealEnv(context.Background(), RealEnvOptions{Today: "smoke", Town: townOfSeam, DocsDir: "/docs", Home: "/home",
		Getenv: noEnv, Files: files.seam(), Run: runner.run, BdGateway: BdGatewayNone})
	if err != nil {
		t.Fatalf("RealEnv: %v", err)
	}
	if got, want := real.Extract.LedgerLines["zephyr"], []string{`{"bead":"zp-a"}`}; !reflect.DeepEqual(got, want) {
		t.Errorf("zephyr ledger = %q, want %q", got, want)
	}
	if got, want := real.Extract.OMCommits["zephyr"], []OMCommit{{At: "2026-09-01T00:00:00Z", Text: `{"threshold": 0.6}`}}; !reflect.DeepEqual(got, want) {
		t.Errorf("zephyr OMCommits = %+v, want %+v", got, want)
	}
	if want := []string{filepath.Join(townOfSeam, "spruce"), filepath.Join(townOfSeam, "zephyr"), townOfSeam}; !reflect.DeepEqual(real.Extract.BeadDirs, want) {
		t.Errorf("BeadDirs = %q, want %q", real.Extract.BeadDirs, want)
	}
	if !slices.Contains(real.Extract.Unreadable, "ledger:spruce") {
		t.Errorf("Unreadable = %q, want the registered rig with no ledger named ledger:spruce", real.Extract.Unreadable)
	}
}

func TestRealEnvRunsBdAtLowPriority(t *testing.T) {
	t.Parallel()
	real, _, _, runner := realWired(t, "smoke")
	var bids []realCall
	// The ported _run is every command at low priority from the directory the
	// caller named, so bd answers here only when both hold: the check is the
	// runner's, and a call that misses either is bd's failure, not a retry.
	runner.answer = func(dir string, argv []string) ([]byte, error) {
		bids = append(bids, realCall{dir: dir, argv: argv})
		if dir != "/beads/dir" {
			return nil, fmt.Errorf("bd ran in %q, not the directory named", dir)
		}
		if len(argv) < 3 || argv[0] != "nice" || argv[1] != "-n" || argv[2] != "15" {
			return nil, errors.New("bd ran without nice -n 15")
		}
		for i := 0; i+1 < len(argv); i++ {
			if argv[i] == "bd" && argv[i+1] == "list" {
				return []byte("[]"), nil
			}
		}
		return nil, errors.New("bd ran without the caller's subcommand")
	}
	out, err := real.Extract.RunBd("/beads/dir", []string{"list", "--all", "--json"})
	if err != nil || string(out) != "[]" {
		t.Fatalf("RunBd = %q, %v; want the runner's answer; bids = %+v", out, err, bids)
	}
	if len(bids) != 1 {
		t.Errorf("RunBd made %d commands, want one", len(bids))
	}

	runner.answer = func(string, []string) ([]byte, error) { return nil, errors.New("bd failed") }
	if _, err := real.Extract.RunBd("/beads/dir", []string{"list"}); err == nil {
		t.Error("RunBd reported no error for a failed bd")
	}
}

// TestRealEnvNamesAnOMHistoryItCannotRead: one rig's failed om history log is a
// named unreadable source, and the other rigs' histories are still read.
func TestRealEnvNamesAnOMHistoryItCannotRead(t *testing.T) {
	t.Parallel()
	town, home := realFixture(t)
	answer := realGit(town)
	runner := &realRunner{answer: func(dir string, argv []string) ([]byte, error) {
		if slices.Contains(argv, "--git-dir") && slices.Contains(argv, "log") &&
			slices.Contains(argv, rigRepo(town, "devops")) {
			return nil, errors.New("git failed")
		}
		return answer(dir, argv)
	}}
	real, err := RealEnv(context.Background(), RealEnvOptions{
		Today: "smoke", Town: town, Home: home, Getenv: noEnv, Run: runner.run, BdGateway: BdGatewayNone,
	})
	if err != nil {
		t.Fatalf("RealEnv: %v", err)
	}
	if !slices.Contains(real.Extract.Unreadable, "om:devops") {
		t.Errorf("Unreadable = %q, want om:devops named", real.Extract.Unreadable)
	}
	if _, ok := real.Extract.OMCommits["devops"]; ok {
		t.Errorf("OMCommits = %v, want the unreadable rig left out", real.Extract.OMCommits)
	}
	want := []OMCommit{
		{At: "2026-09-01T00:00:00Z", Text: `{"threshold": 0.7}`},
		{At: "2026-10-01T00:00:00Z", Text: ""},
	}
	if got := real.Extract.OMCommits["gastown"]; !reflect.DeepEqual(got, want) {
		t.Errorf("gastown OMCommits = %+v, want %+v", got, want)
	}
}

// TestRealEnvStopsWhenEveryOMHistoryFails: when the om history log fails for
// every rig, the wiring stops with an error naming the om history.
func TestRealEnvStopsWhenEveryOMHistoryFails(t *testing.T) {
	t.Parallel()
	town, home := realFixture(t)
	answer := realGit(town)
	runner := &realRunner{answer: func(dir string, argv []string) ([]byte, error) {
		if slices.Contains(argv, "--git-dir") && slices.Contains(argv, "log") {
			return nil, errors.New("no origin/main")
		}
		return answer(dir, argv)
	}}
	_, err := RealEnv(context.Background(), RealEnvOptions{
		Today: "smoke", Town: town, Home: home, Getenv: noEnv, Run: runner.run, BdGateway: BdGatewayNone,
	})
	if err == nil || !strings.Contains(err.Error(), "om history") {
		t.Errorf("RealEnv error = %v, want an error naming om history", err)
	}
}

func TestRealEnvStopsOnAMalformedHistoryLine(t *testing.T) {
	t.Parallel()
	town, home := realFixture(t)
	runner := &realRunner{answer: func(_ string, argv []string) ([]byte, error) {
		if len(argv) > 6 && argv[6] == "log" && argv[5] == rigRepo(town, "gastown") {
			return []byte("just-a-time\n"), nil
		}
		return nil, nil
	}}
	_, err := RealEnv(context.Background(), RealEnvOptions{Today: "smoke", Town: town, Home: home, Getenv: noEnv, Run: runner.run, BdGateway: BdGatewayNone})
	if err == nil || !strings.Contains(err.Error(), "not a time and a commit") {
		t.Errorf("RealEnv error = %v, want the malformed line refused", err)
	}
}

func TestRealEnvNeedsARunner(t *testing.T) {
	t.Parallel()
	if _, err := RealEnv(context.Background(), RealEnvOptions{Town: t.TempDir(), Getenv: noEnv, BdGateway: BdGatewayNone}); err == nil {
		t.Fatal("RealEnv wired a town with no runner")
	}
}

// gatewayCheck is an injected gateway check that refuses when BD_GATEWAY_URL is
// unset, the way the forwarder refuses a bd in forwarder mode with no gateway. It
// reads only the getenv it is given.
func gatewayCheck(getenv func(string) string) error {
	if getenv("BD_GATEWAY_URL") == "" {
		return refusedGateway(getenv)
	}
	return nil
}

// refusedGateway is the refusal a forwarder's check gives: it names BD_GATEWAY_URL.
// A test that must not read the host's environment injects it directly.
func refusedGateway(func(string) string) error {
	return errors.New("gtwrap: BD_GATEWAY_URL is unset, and bd is in forwarder mode")
}

// TestRealEnvGatewayRefuses pins the extract's gateway guard: an injected check
// that refuses makes RealEnv refuse before any command runs, a check that passes
// builds the bd runner, and the explicit opt-out builds it with no check
// (gt-g8oimf).
func TestRealEnvGatewayRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		check   BdGatewayCheck
		env     map[string]string
		wantErr string // empty means RealEnv builds the bd runner
	}{
		{name: "a refusing check stops the extract before any command", check: gatewayCheck,
			env: map[string]string{}, wantErr: "BD_GATEWAY_URL"},
		{name: "a passing check builds the bd runner", check: gatewayCheck,
			env: map[string]string{"BD_GATEWAY_URL": "http://gateway:7440"}},
		{name: "the explicit opt-out builds the bd runner", check: BdGatewayNone, env: map[string]string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, home := realFixture(t)
			runner := &realRunner{answer: realGit(town)}
			real, err := RealEnv(context.Background(), RealEnvOptions{
				Today: "smoke", Town: town, DocsDir: t.TempDir(), Home: home, Run: runner.run,
				Getenv:    func(name string) string { return tc.env[name] },
				BdGateway: tc.check,
			})
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("RealEnv refused a bd that needs no gateway: %v", err)
				}
				if real.Extract.RunBd == nil {
					t.Fatal("RealEnv built no bd runner")
				}
				return
			}
			if err == nil {
				t.Fatalf("RealEnv wired the extract with no gateway, want a refusal naming %s", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("RealEnv error = %q, want it to name %s", err, tc.wantErr)
			}
			if len(runner.calls) != 0 {
				t.Fatalf("RealEnv ran %d commands before refusing, want none", len(runner.calls))
			}
		})
	}
}

// TestRealEnvRequiresAGatewayDecision pins that the gateway check is a required
// decision: options that leave BdGateway unset refuse with the named error
// before a command runs, rather than running as if the forwarder were healthy.
// BdGatewayNone is the explicit opt-out (gt-g8oimf, gt-xzo9xr).
func TestRealEnvRequiresAGatewayDecision(t *testing.T) {
	t.Parallel()
	town, home := realFixture(t)
	runner := &realRunner{answer: realGit(town)}
	_, err := RealEnv(context.Background(), RealEnvOptions{
		Today: "smoke", Town: town, DocsDir: t.TempDir(), Home: home, Getenv: noEnv, Run: runner.run,
	})
	if !errors.Is(err, errNoBdGatewayDecision) {
		t.Fatalf("RealEnv error = %v, want %v", err, errNoBdGatewayDecision)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("RealEnv ran %d commands before refusing, want none", len(runner.calls))
	}
}

// TestRunAnalysisRequiresAGatewayDecision pins that the analysis's in-process
// extract makes the same required decision: options that leave BdGateway unset
// refuse with the named error before any command runs, rather than defaulting
// to no check (gt-xzo9xr).
func TestRunAnalysisRequiresAGatewayDecision(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	opts := analysisOptions(town)
	opts.Extract, opts.BdGateway = nil, nil
	env, calls := analysisEnv(t, town, dayDir, nil)
	_, err := RunAnalysis(context.Background(), env, opts)
	if !errors.Is(err, errNoAnalysisBdGatewayDecision) {
		t.Fatalf("RunAnalysis error = %v, want %v", err, errNoAnalysisBdGatewayDecision)
	}
	if len(*calls) != 0 {
		t.Fatalf("RunAnalysis ran %d commands before refusing, want none", len(*calls))
	}
}

// TestInProcessExtractRefusesWithTheGatewayCheck pins that the analysis's
// in-process extract hands its gateway check to RealEnv: a refusal stops the run
// before any command, and the refusal names BD_GATEWAY_URL (gt-g8oimf).
func TestInProcessExtractRefusesWithTheGatewayCheck(t *testing.T) {
	t.Parallel()
	town, home := realFixture(t)
	runner := &realRunner{answer: realGit(town)}
	extract := inProcessExtract(time.Now(), home, runner.run, refusedGateway)
	_, err := extract(context.Background(), town, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "BD_GATEWAY_URL") {
		t.Fatalf("inProcessExtract error = %v, want a refusal naming BD_GATEWAY_URL", err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("inProcessExtract ran %d commands before refusing, want none", len(runner.calls))
	}
}

// TestCommandsWireRefusesWithTheGatewayCheck pins that the extract command's
// default wiring hands Commands.BdGateway to RealEnv: the refusal comes back from
// Wire before the town is read (gt-g8oimf).
func TestCommandsWireRefusesWithTheGatewayCheck(t *testing.T) {
	t.Parallel()
	c := Commands{Today: "smoke", Town: t.TempDir(), BdGateway: refusedGateway}.withDefaults()
	_, err := c.Wire(context.Background())
	if err == nil || !strings.Contains(err.Error(), "BD_GATEWAY_URL") {
		t.Fatalf("Wire error = %v, want a refusal naming BD_GATEWAY_URL", err)
	}
}

// TestRealEnvGatewayChildEnv pins that the extract's bd child keeps the gateway
// pair the forwarder needs, and drops a secret the allowlist does not name.
func TestRealEnvGatewayChildEnv(t *testing.T) {
	t.Parallel()
	got := childEnv(DefaultAllowEnv, nil, fakeParentEnv(map[string]string{
		"BD_GATEWAY_URL":        "http://host.docker.internal:7440",
		"BD_GATEWAY_TOKEN_FILE": "/run/gt/bd-gateway/token",
		"BD_GATEWAY_TOKEN":      "parent-only",
	}))
	want := []string{"BD_GATEWAY_URL=http://host.docker.internal:7440", "BD_GATEWAY_TOKEN_FILE=/run/gt/bd-gateway/token"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("childEnv(DefaultAllowEnv) = %q, want %q", got, want)
	}
}

func TestRealEnvStopsWhenTheHomeCannotBeFound(t *testing.T) {
	t.Parallel()
	// The claude workspace is read from the town's route table, not the home
	// directory, so a home that cannot be found is the town defaults' refusal
	// alone and is not named as a claude workspace (gt-7et6ab).
	runner := &realRunner{answer: func(string, []string) ([]byte, error) { return nil, nil }}
	_, err := RealEnv(context.Background(), RealEnvOptions{
		Today: "smoke", Town: t.TempDir(), DocsDir: t.TempDir(), Getenv: noEnv, Run: runner.run,
		BdGateway: BdGatewayNone,
		HomeDir:   func() (string, error) { return "", errors.New("no home directory") },
	})
	if err == nil || err.Error() != "real env: no home directory" {
		t.Errorf("RealEnv error = %v, want %q", err, "real env: no home directory")
	}
}

func TestRealEnvDoesNotWriteTheTown(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	runner := &realRunner{answer: func(string, []string) ([]byte, error) { return nil, nil }}
	if _, err := RealEnv(context.Background(), RealEnvOptions{
		Today: "smoke", Town: town, DocsDir: t.TempDir(), Home: t.TempDir(), Getenv: noEnv, Run: runner.run,
		BdGateway: BdGatewayNone,
	}); err != nil {
		t.Fatalf("RealEnv: %v", err)
	}
	// The wiring reads the town; the extract's writes and the caches' are its
	// callers', so wiring a town leaves it exactly as it was. This is what lets
	// the hourly smoke run over the live town.
	entries, err := os.ReadDir(town)
	if err != nil {
		t.Fatalf("list %s: %v", town, err)
	}
	if len(entries) != 0 {
		t.Errorf("wiring the town made %d entries in it: %v", len(entries), entries)
	}
}

func TestRealEnvStopsOnASourceDirectoryItCannotList(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, rel, want string }{
		{"usage", ".runtime/usage/beads", "usage"},
		{"overrun", ".runtime/overrun-guard", "overrun"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			path := filepath.Join(town, tc.rel)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatalf("make %s: %v", filepath.Dir(path), err)
			}
			// A link to itself: every read of it fails, and not as a missing path.
			if err := os.Symlink(path, path); err != nil {
				t.Fatalf("symlink %s: %v", path, err)
			}
			runner := &realRunner{answer: func(string, []string) ([]byte, error) { return nil, nil }}
			_, err := RealEnv(context.Background(), RealEnvOptions{
				Today: "smoke", Town: town, DocsDir: t.TempDir(), Home: t.TempDir(), Getenv: noEnv, Run: runner.run,
				BdGateway: BdGatewayNone,
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("RealEnv error = %v, want the %s directory refused", err, tc.want)
			}
		})
	}
}

func TestRealEnvListsNothingWhereAFileSits(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	townFile(t, town, ".runtime/usage/beads", "not a directory")
	townFile(t, town, ".runtime/overrun-guard", "not a directory")
	runner := &realRunner{answer: func(string, []string) ([]byte, error) { return nil, nil }}
	real, err := RealEnv(context.Background(), RealEnvOptions{
		Today: "smoke", Town: town, DocsDir: t.TempDir(), Home: t.TempDir(), Getenv: noEnv, Run: runner.run,
		BdGateway: BdGatewayNone,
	})
	if err != nil {
		t.Fatalf("RealEnv: %v", err)
	}
	if len(real.Extract.UsageFiles) != 0 || len(real.Extract.OverrunStates) != 0 {
		t.Errorf("a source path holding a file listed %d usage files and %d overrun states",
			len(real.Extract.UsageFiles), len(real.Extract.OverrunStates))
	}
}

// seamFiles is a RealFiles over a town that exists only in these maps: files by
// path, and the entries each directory lists. A path in neither map reads as
// absent, except a file's own path, which lists no entries as a file does.
type seamFiles struct {
	files map[string]string
	dirs  map[string][]DirEntry
	errs  map[string]error
}

// seam is the file seam the wiring takes.
func (f seamFiles) seam() RealFiles {
	return RealFiles{
		ReadFile: func(path string) ([]byte, error) {
			if err, ok := f.errs[path]; ok {
				return nil, err
			}
			data, ok := f.files[path]
			if !ok {
				return nil, fs.ErrNotExist
			}
			return []byte(data), nil
		},
		ReadDir: func(dir string) ([]DirEntry, error) {
			if err, ok := f.errs[dir]; ok {
				return nil, err
			}
			if entries, ok := f.dirs[dir]; ok {
				return entries, nil
			}
			if _, isFile := f.files[dir]; isFile {
				return nil, nil
			}
			return nil, fs.ErrNotExist
		},
	}
}

// seamWired builds the wiring over files with one registered rig and its ledger
// added, so every case has a town to read and a case that reads the host's
// filesystem instead finds nothing. A case that names its own rigs file, or
// marks it unreadable, keeps it.
func seamWired(t *testing.T, files seamFiles) (RealTown, error) {
	t.Helper()
	if files.files == nil {
		files.files = map[string]string{}
	}
	if files.dirs == nil {
		files.dirs = map[string][]DirEntry{}
	}
	rigsPath := filepath.Join(townOfSeam, "mayor", "rigs.json")
	_, hasRigs := files.files[rigsPath]
	_, rigsErr := files.errs[rigsPath]
	if !hasRigs && !rigsErr {
		files.files[rigsPath] = `{"version":1,"rigs":{"gastown":{}}}`
	}
	files.files[filepath.Join(townOfSeam, ".runtime", "landings", "gastown.jsonl")] = `{"bead":"gt-a"}` + "\n"
	runner := &realRunner{answer: realGit(townOfSeam)}
	return RealEnv(context.Background(), RealEnvOptions{
		Today: "smoke", Town: townOfSeam, DocsDir: "/docs", Home: "/home", Getenv: noEnv, Files: files.seam(), Run: runner.run,
		BdGateway: BdGatewayNone,
	})
}

// townOfSeam is the town of the file-seam cases: a path no host has.
const townOfSeam = "/seam-town"

// TestRealEnvNamesAnEventsFeedItCannotRead: a feed that exists but cannot be
// read is a named unreadable source, not a town that never logged an event, so
// the extract does not read every dispatch as missing.
func TestRealEnvNamesAnEventsFeedItCannotRead(t *testing.T) {
	t.Parallel()
	eventsPath := filepath.Join(townOfSeam, events.EventsFile)
	real, err := seamWired(t, seamFiles{errs: map[string]error{eventsPath: fs.ErrPermission}})
	if err != nil {
		t.Fatalf("RealEnv: %v", err)
	}
	if real.Extract.EventLines != nil {
		t.Errorf("EventLines = %q, want nil for a feed it cannot read", real.Extract.EventLines)
	}
	if !slices.Contains(real.Extract.Unreadable, "events") {
		t.Errorf("Unreadable = %v, want the events feed named", real.Extract.Unreadable)
	}
}

func TestRealEnvReadsThroughItsFileSeam(t *testing.T) {
	t.Parallel()
	files := seamFiles{
		files: map[string]string{
			filepath.Join(townOfSeam, "mayor", "rigs.json"):                             `{"version":1,"rigs":{"gastown":{}}}`,
			filepath.Join(townOfSeam, ".runtime", "landings", "reviews.jsonl"):          `{"bead":"gt-a"}` + "\n",
			filepath.Join(townOfSeam, ".runtime", "usage", "beads", "gt-a.work.json"):   `{"models":{"m":{"calls":2}}}`,
			filepath.Join(townOfSeam, ".runtime", "overrun-guard", "gt-a.json"):         `{"stop_began_at":"2026-10-01T00:00:00Z"}`,
			filepath.Join(townOfSeam, ".runtime", "metrics", "cache", handoffCacheName): `{"gt-a":120}`,
			filepath.Join(townOfSeam, events.EventsFile):                                `{"type":"sling","bead":"gt-a"}` + "\n",
		},
		dirs: map[string][]DirEntry{
			filepath.Join(townOfSeam, ".runtime", "usage", "beads"): {{Name: "gt-a.work.json"}},
			filepath.Join(townOfSeam, ".runtime", "overrun-guard"):  {{Name: "gt-a.json"}},
		},
	}
	real, err := seamWired(t, files)
	if err != nil {
		t.Fatalf("RealEnv: %v", err)
	}
	if got, want := real.Extract.LedgerLines["gastown"], []string{`{"bead":"gt-a"}`}; !reflect.DeepEqual(got, want) {
		t.Errorf("gastown ledger = %q, want the seam's %q", got, want)
	}
	if len(real.Extract.UsageFiles) != 1 || len(real.Extract.OverrunStates) != 1 {
		t.Errorf("read %d usage files and %d overrun states through the seam, want one of each",
			len(real.Extract.UsageFiles), len(real.Extract.OverrunStates))
	}
	if real.Extract.HandoffCache["gt-a"] != 120 {
		t.Errorf("HandoffCache = %v, want the seam's gt-a", real.Extract.HandoffCache)
	}
	if got, want := real.Extract.EventLines, []string{`{"type":"sling","bead":"gt-a"}`}; !reflect.DeepEqual(got, want) {
		t.Errorf("EventLines = %q, want the seam's feed %q", got, want)
	}
}

func TestRealEnvSkipsSourceFilesItCannotUse(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		usage, overrun string
	}{
		{"malformed", `{"models":`, `{"stop_began_at":`},
		{"wrong shape", `{"models":"not an object"}`, `{"stop_began_at":[1]}`},
		{"empty object", `{}`, `{}`},
		{"null", `null`, `null`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			usagePath := filepath.Join(townOfSeam, ".runtime", "usage", "beads", "gt-a.work.json")
			overrunPath := filepath.Join(townOfSeam, ".runtime", "overrun-guard", "gt-a.json")
			files := seamFiles{
				files: map[string]string{usagePath: tc.usage, overrunPath: tc.overrun},
				dirs: map[string][]DirEntry{
					filepath.Dir(usagePath):   {{Name: "gt-a.work.json"}},
					filepath.Dir(overrunPath): {{Name: "gt-a.json"}},
				},
			}
			real, err := seamWired(t, files)
			if err != nil {
				t.Fatalf("RealEnv: %v", err)
			}
			// The ported real_env leaves such a file out rather than reading it
			// as an empty record: the footer counts what it read, and a file it
			// could not use is not a bead.
			if len(real.Extract.UsageFiles) != 0 {
				t.Errorf("UsageFiles = %v, want the %s file left out", real.Extract.UsageFiles, tc.name)
			}
			if len(real.Extract.OverrunStates) != 0 {
				t.Errorf("OverrunStates = %v, want the %s file left out", real.Extract.OverrunStates, tc.name)
			}
		})
	}
}

func TestRealEnvReadsAMissingCacheAsEmpty(t *testing.T) {
	t.Parallel()
	real, err := seamWired(t, seamFiles{})
	if err != nil {
		t.Fatalf("RealEnv: %v", err)
	}
	if real.Extract.HandoffCache == nil || len(real.Extract.HandoffCache) != 0 {
		t.Errorf("HandoffCache = %v, want an empty map for a town with no cache yet", real.Extract.HandoffCache)
	}
	if cache := real.Extract.Diffs.(*GitDiffSource).Cache; len(cache) != 0 {
		t.Errorf("diff cache = %v, want empty for a town with no cache yet", cache)
	}
}

func TestRealEnvRefusesACacheItCannotDecode(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, cache string }{
		{"handoff", handoffCacheName},
		{"diffstats", diffstatsCacheName},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(townOfSeam, ".runtime", "metrics", "cache", tc.cache)
			files := seamFiles{files: map[string]string{path: `{"gt-a":`}}
			_, err := seamWired(t, files)
			// A cache that is there and cannot be decoded is corruption, not a
			// first run: read as empty it would silently cost every commit's
			// git show again on every later run.
			if err == nil || !strings.Contains(err.Error(), tc.cache) {
				t.Errorf("RealEnv error = %v, want %s named", err, tc.cache)
			}
		})
	}
}

func TestRealEnvRefusesACacheItCannotRead(t *testing.T) {
	t.Parallel()
	// A cache that is there and denied reads as no cache at all if the failure
	// is taken for absence, so the read's error is the wiring's to report.
	path := filepath.Join(townOfSeam, ".runtime", "metrics", "cache", handoffCacheName)
	files := seamFiles{errs: map[string]error{path: fs.ErrPermission}}
	_, err := seamWired(t, files)
	if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), handoffCacheName) {
		t.Errorf("RealEnv error = %v, want %s's permission failure", err, handoffCacheName)
	}
}

// TestTownRootResolutionOrder is the order gt-kjm3g8 names: opts.Town, then
// TOWN_METRICS_TOWN, then the workspace the process runs in, then Home/gt. A
// workspace made of a working directory or GT_TOWN_ROOT is the same level here:
// the finder is the one that walks. The finder is injected, so no case starts a
// process or reads the host's directory.
func TestTownRootResolutionOrder(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, town, fromEnv, home, workspace, want string
		finderErr                                  error
	}{
		{name: "the argument wins", town: "/t", fromEnv: "/e", home: "/h", workspace: "/w", want: "/t"},
		{name: "the environment next", fromEnv: "/e", home: "/h", workspace: "/w", want: "/e"},
		{name: "the workspace next", home: "/h", workspace: "/w", want: "/w"},
		{name: "a workspace that was never found takes the home's gt", home: "/h", finderErr: workspace.ErrNotFound, want: "/h/gt"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			find := func() (string, error) {
				if tc.finderErr != nil {
					return "", tc.finderErr
				}
				return tc.workspace, nil
			}
			got, err := townRoot(tc.town, tc.fromEnv, tc.home, find)
			if err != nil {
				t.Fatalf("townRoot: %v", err)
			}
			if got != tc.want {
				t.Errorf("townRoot(town=%q, env=%q, home=%q, workspace=%q) = %q, want %q",
					tc.town, tc.fromEnv, tc.home, tc.workspace, got, tc.want)
			}
		})
	}
}

// TestTownRootRefusesAFinderThatFailed: a finder failing for any reason but a
// workspace that is not there is a lookup that could not run, and it must stop
// the wiring rather than hand back Home/gt as if the town were absent.
func TestTownRootRefusesAFinderThatFailed(t *testing.T) {
	t.Parallel()
	boom := errors.New("getwd: permission denied")
	_, err := townRoot("", "", "/h", func() (string, error) { return "", boom })
	if !errors.Is(err, boom) {
		t.Fatalf("townRoot error = %v, want the finder's failure", err)
	}
}

// TestTownRootRefusesAFinderWithNoRoot: a finder returning an empty root and no
// error is a broken answer, and taking Home/gt for it would hide that.
func TestTownRootRefusesAFinderWithNoRoot(t *testing.T) {
	t.Parallel()
	_, err := townRoot("", "", "/h", func() (string, error) { return "", nil })
	if err == nil || !strings.Contains(err.Error(), "no root") {
		t.Fatalf("townRoot error = %v, want an empty root refused", err)
	}
}

// TestRealEnvRefusesAWorkspaceFinderThatFailed: the wiring passes the finder's
// failure up instead of substituting Home/gt for a lookup that could not run.
func TestRealEnvRefusesAWorkspaceFinderThatFailed(t *testing.T) {
	t.Parallel()
	boom := errors.New("getwd: permission denied")
	runner := &realRunner{answer: realGit("/t")}
	_, err := RealEnv(context.Background(), RealEnvOptions{
		Today: "smoke", Home: "/home", Getenv: noEnv, Files: seamFiles{}.seam(), Run: runner.run,
		BdGateway:     BdGatewayNone,
		WorkspaceRoot: func() (string, error) { return "", boom },
	})
	if !errors.Is(err, boom) {
		t.Fatalf("RealEnv error = %v, want the finder's failure", err)
	}
}

// TestTownRootPrefersWorkspaceOverHome drives the wiring, not the helper: the
// town the wiring builds is the workspace's, never the home directory's gt. The
// pod's HOME is /root and its town is elsewhere, so Home/gt names no town there
// (gt-kjm3g8).
func TestTownRootPrefersWorkspaceOverHome(t *testing.T) {
	t.Parallel()
	town, home := realFixture(t)
	runner := &realRunner{answer: realGit(town)}
	real, err := RealEnv(context.Background(), RealEnvOptions{
		Today: "smoke", Home: home, Getenv: noEnv, Files: seamFiles{}.seam(), Run: runner.run,
		BdGateway:     BdGatewayNone,
		WorkspaceRoot: func() (string, error) { return town, nil },
	})
	if err != nil {
		t.Fatalf("RealEnv: %v", err)
	}
	if real.Town != town {
		t.Errorf("Town = %q, want the workspace %s (home/gt is %s)", real.Town, town, filepath.Join(home, "gt"))
	}
}

func TestDocsDirDefaults(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, docs, fromEnv, town, want string
	}{
		{"the argument wins", "/d", "/e", "/t", "/d"},
		{"the environment next", "", "/e", "/t", "/e"},
		{"the town's metrics-docs last", "", "", "/t", "/t/.runtime/metrics-docs"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := docsDir(tc.docs, tc.fromEnv, tc.town); got != tc.want {
				t.Errorf("docsDir(%q, %q, %q) = %q, want %q", tc.docs, tc.fromEnv, tc.town, got, tc.want)
			}
		})
	}
}

// TestDocsDirDefaultsToTheTownInTheWiring drives RealEnv, the production caller:
// with no DocsDir option and no TOWN_METRICS_DOCS the digest directory is the
// resolved town's metrics-docs, even though Home names a different directory.
func TestDocsDirDefaultsToTheTownInTheWiring(t *testing.T) {
	t.Parallel()
	town, home := realFixture(t)
	runner := &realRunner{answer: realGit(town)}
	real, err := RealEnv(context.Background(), RealEnvOptions{
		Today: "smoke", Home: home, Getenv: noEnv, Files: seamFiles{}.seam(), Run: runner.run,
		BdGateway:     BdGatewayNone,
		WorkspaceRoot: func() (string, error) { return town, nil },
	})
	if err != nil {
		t.Fatalf("RealEnv: %v", err)
	}
	if want := filepath.Join(town, ".runtime", "metrics-docs"); real.DocsDir != want {
		t.Errorf("DocsDir = %q, want the town's %q", real.DocsDir, want)
	}
}

func TestRealEnvDefaultsFromTheEnvironment(t *testing.T) {
	t.Parallel()
	town, home := realFixture(t)
	docs := filepath.Join(home, "docs-env")
	fromEnv := map[string]string{envTown: town, envDocs: docs}
	runner := &realRunner{answer: realGit(town)}
	real, err := RealEnv(context.Background(), RealEnvOptions{Today: "smoke", Home: home, Run: runner.run, BdGateway: BdGatewayNone,
		Getenv: func(name string) string { return fromEnv[name] }})
	if err != nil {
		t.Fatalf("RealEnv: %v", err)
	}
	if real.Town != town {
		t.Errorf("Town = %q, want %s's %s", real.Town, envTown, town)
	}
	if real.DocsDir != docs {
		t.Errorf("DocsDir = %q, want %s's %s", real.DocsDir, envDocs, docs)
	}
	if !slices.Contains(real.Extract.BeadDirs, town) {
		t.Errorf("BeadDirs = %q, want the town %q listed", real.Extract.BeadDirs, town)
	}
}

// realCacheEnv is an extract env whose diff source holds one cached commit and
// whose handoff cache holds one bead.
func realCacheEnv() ExtractEnv {
	return ExtractEnv{
		Diffs: &GitDiffSource{Cache: DiffCache{
			{Rig: "gastown", Commit: "abc1234"}: {
				LinesAdded: 9, LinesDeleted: 1, FilesTouched: 2, FileEntropy: 2.5, PackageEntropy: 1,
			},
		}},
		HandoffCache: map[string]int{"gt-a": 55},
	}
}

func TestSaveCachesWritesBothCaches(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := SaveCaches(realCacheEnv(), town); err != nil {
		t.Fatalf("SaveCaches: %v", err)
	}
	cacheDir := filepath.Join(town, ".runtime", "metrics", "cache")
	handoff, err := readCache[map[string]int](hostFiles(), filepath.Join(cacheDir, handoffCacheName))
	if err != nil || !reflect.DeepEqual(handoff, map[string]int{"gt-a": 55}) {
		t.Errorf("%s = %v, %v; want the bead's bytes", handoffCacheName, handoff, err)
	}
	docs, err := readCache[map[string]diffStatDoc](hostFiles(), filepath.Join(cacheDir, diffstatsCacheName))
	want := map[string]diffStatDoc{"gastown:abc1234": {
		LinesAdded: 9, LinesDeleted: 1, FilesTouched: 2, FileEntropy: 2.5, PackageEntropy: 1,
	}}
	if err != nil || !reflect.DeepEqual(docs, want) {
		t.Errorf("%s = %v, %v; want %v", diffstatsCacheName, docs, err, want)
	}
}

func TestRealEnvReadsCachesThatSaveCachesWrote(t *testing.T) {
	t.Parallel()
	town, home := realFixture(t)
	if err := SaveCaches(realCacheEnv(), town); err != nil {
		t.Fatalf("SaveCaches: %v", err)
	}
	runner := &realRunner{answer: realGit(town)}
	real, err := RealEnv(context.Background(), RealEnvOptions{Today: "smoke", Town: town, Home: home, Getenv: noEnv, Run: runner.run, BdGateway: BdGatewayNone})
	if err != nil {
		t.Fatalf("RealEnv: %v", err)
	}
	if !reflect.DeepEqual(real.Extract.HandoffCache, map[string]int{"gt-a": 55}) {
		t.Errorf("HandoffCache = %v, want the saved cache", real.Extract.HandoffCache)
	}
	cache := real.Extract.Diffs.(*GitDiffSource).Cache
	want := DiffStat{LinesAdded: 9, LinesDeleted: 1, FilesTouched: 2, FileEntropy: 2.5, PackageEntropy: 1}
	if got := cache[DiffKey{Rig: "gastown", Commit: "abc1234"}]; !sameStat(got, want) {
		t.Errorf("diff cache entry = %+v, want the saved %+v", got, want)
	}
}

// estimateBdList is the estimate wiring's `bd list`: gt-a is closed and carries
// an sp: label, so its estimate is read; gt-b is closed and carries none.
const estimateBdList = `[{"id":"gt-a","created_at":"2026-10-12T00:00:00Z","closed_at":"2026-10-14T00:00:00Z","status":"closed","issue_type":"task","labels":["sp:3"]},
{"id":"gt-b","created_at":"2026-10-12T00:00:00Z","closed_at":"2026-10-14T00:00:00Z","status":"closed","issue_type":"task"}]`

// estimateBdComments is gt-a's `bd comments`: the SP ESTIMATE whose created
// time is its estimate time.
const estimateBdComments = `[{"text":"SP ESTIMATE v1 sp:3","created_at":"2026-10-13T00:00:00Z"}]`

// TestEstimateCacheWiringRoundTrip: the estimate time the extract read for a
// closed bead is in estimated_at.json, and the next RealEnv loads it back.
func TestEstimateCacheWiringRoundTrip(t *testing.T) {
	t.Parallel()
	town, home := realFixture(t)
	const want = "2026-10-13T00:00:00Z"
	answer := func(dir string, argv []string) ([]byte, error) {
		if len(argv) > 4 && argv[3] == "bd" && argv[4] == "list" {
			return []byte(estimateBdList), nil
		}
		if len(argv) > 4 && argv[3] == "bd" && argv[4] == "comments" {
			return []byte(estimateBdComments), nil
		}
		return realGit(town)(dir, argv)
	}
	runner := &realRunner{answer: answer}
	wired := func() RealTown {
		real, err := RealEnv(context.Background(), RealEnvOptions{Today: "smoke", Town: town, Home: home, Getenv: noEnv, Run: runner.run, BdGateway: BdGatewayNone})
		if err != nil {
			t.Fatalf("RealEnv: %v", err)
		}
		return real
	}
	real := wired()
	extractRun(t, real.Extract)
	if got := real.Extract.EstimateCache["gt-a"]; got != want {
		t.Fatalf("EstimateCache = %v, want gt-a's estimate %s", got, want)
	}
	if err := SaveCaches(real.Extract, town); err != nil {
		t.Fatalf("SaveCaches: %v", err)
	}
	if got := wired().Extract.EstimateCache["gt-a"]; got != want {
		t.Errorf("EstimateCache after the round trip = %q, want %s", got, want)
	}
}

// TestEstimateCacheWiringCorruptAndMissing: no estimated_at.json reads as an
// empty cache; one that does not decode is an error naming the file.
func TestEstimateCacheWiringCorruptAndMissing(t *testing.T) {
	t.Parallel()
	real, err := seamWired(t, seamFiles{})
	if err != nil {
		t.Fatalf("RealEnv: %v", err)
	}
	if real.Extract.EstimateCache == nil || len(real.Extract.EstimateCache) != 0 {
		t.Errorf("EstimateCache = %v, want an empty map for a town with no cache yet", real.Extract.EstimateCache)
	}
	path := filepath.Join(townOfSeam, ".runtime", "metrics", "cache", estimateCacheName)
	if _, err := seamWired(t, seamFiles{files: map[string]string{path: `{"gt-a":`}}); err == nil || !strings.Contains(err.Error(), estimateCacheName) {
		t.Errorf("RealEnv error = %v, want %s named", err, estimateCacheName)
	}
}

func TestSaveCachesRefusesAnEmptyTown(t *testing.T) {
	t.Parallel()
	if err := SaveCaches(realCacheEnv(), ""); err == nil {
		t.Fatal("SaveCaches wrote a cache with no town named")
	}
}

func TestSaveCachesStopsOnATownItCannotWriteInto(t *testing.T) {
	t.Parallel()
	town := filepath.Join(t.TempDir(), "town")
	if err := os.WriteFile(town, nil, 0o644); err != nil {
		t.Fatalf("make %s: %v", town, err)
	}
	if err := SaveCaches(realCacheEnv(), town); err == nil {
		t.Fatal("SaveCaches wrote under a town that is a file")
	}
}

func TestSaveCachesStopsWhenACacheFileCannotBeReplaced(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	// A directory in the cache file's place: the rename of the written file
	// onto it is refused, so the save stops rather than dropping the cache.
	if err := os.MkdirAll(filepath.Join(town, ".runtime", "metrics", "cache", handoffCacheName), 0o755); err != nil {
		t.Fatalf("make the blocking directory: %v", err)
	}
	err := SaveCaches(realCacheEnv(), town)
	if err == nil || !strings.Contains(err.Error(), handoffCacheName) {
		t.Errorf("SaveCaches error = %v, want %s named", err, handoffCacheName)
	}
}

func TestSaveCachesRefusesADiffSourceWithoutACache(t *testing.T) {
	t.Parallel()
	env := realCacheEnv()
	env.Diffs = extractFakeDiffs{}
	if err := SaveCaches(env, t.TempDir()); err == nil {
		t.Fatal("SaveCaches saved a diff source that keeps no cache")
	}
}
