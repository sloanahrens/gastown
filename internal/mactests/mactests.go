// Package mactests reads the named list of tests the Mac test run
// runs. It parses the list only and runs nothing.
package mactests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
)

// Entry is one named test; Held is the reason it is held, empty when it runs.
type Entry struct {
	Name string
	Held string
}

// Package is one package directory's entries.
type Package struct {
	Dir     string
	Entries []Entry
}

// Parse reads `run <dir> <Test>` and `held <dir> <Test> <reason>` lines,
// skipping blank and `#` lines, and returns entries grouped by package dir in
// sorted order, each package's entries sorted by test name. A dir must be a
// clean relative path and a name a Go identifier starting with Test.
func Parse(list string) ([]Package, error) {
	var pkgs []Package
	byDir := map[string]int{}
	seenAt := map[[2]string]int{}
	for n, raw := range strings.Split(list, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		switch {
		case f[0] != "run" && f[0] != "held":
			return nil, fmt.Errorf("line %d: unknown entry %q", n+1, line)
		case len(f) < 3 || (f[0] == "run" && len(f) != 3):
			return nil, fmt.Errorf("line %d: %s entry needs a package dir and a test name, and no more", n+1, f[0])
		case f[0] == "held" && len(f) == 3:
			return nil, fmt.Errorf("line %d: held entry has no reason", n+1)
		}
		if !fs.ValidPath(f[1]) || f[1] == "." {
			return nil, fmt.Errorf("line %d: package dir %q is not a clean relative package path", n+1, f[1])
		}
		if !token.IsIdentifier(f[2]) || !strings.HasPrefix(f[2], "Test") {
			return nil, fmt.Errorf("line %d: test name %q is not a Go identifier starting with Test", n+1, f[2])
		}
		key := [2]string{f[1], f[2]}
		if prev, ok := seenAt[key]; ok {
			return nil, fmt.Errorf("line %d: duplicate entry for %s %s, first on line %d", n+1, f[1], f[2], prev)
		}
		seenAt[key] = n + 1
		i, ok := byDir[f[1]]
		if !ok {
			i = len(pkgs)
			byDir[f[1]] = i
			pkgs = append(pkgs, Package{Dir: f[1]})
		}
		pkgs[i].Entries = append(pkgs[i].Entries, Entry{Name: f[2], Held: strings.Join(f[3:], " ")})
	}
	sort.Slice(pkgs, func(i, j int) bool { return pkgs[i].Dir < pkgs[j].Dir })
	for i := range pkgs {
		sort.Slice(pkgs[i].Entries, func(a, b int) bool { return pkgs[i].Entries[a].Name < pkgs[i].Entries[b].Name })
	}
	return pkgs, nil
}

// Result is one listed test's verdict: pass, fail, skip, or missing when no
// terminating event named it.
type Result struct {
	Package string `json:"package"`
	Test    string `json:"test"`
	Result  string `json:"result"`
}

// Judge returns one result per listed name, in order, from one package's go
// test -json stream; non-JSON lines and other packages' events are ignored,
// and fail wins over a later pass or skip.
func Judge(pkg string, names []string, stream io.Reader) ([]Result, error) {
	data, err := io.ReadAll(stream)
	if err != nil {
		return nil, fmt.Errorf("reading test stream for %s: %w", pkg, err)
	}
	verdict := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		var ev struct{ Action, Package, Test string }
		if json.Unmarshal([]byte(line), &ev) != nil || ev.Package != pkg || ev.Test == "" {
			continue
		}
		if ev.Action == "fail" || ev.Action == "pass" || ev.Action == "skip" {
			if ev.Action == "fail" || verdict[ev.Test] != "fail" {
				verdict[ev.Test] = ev.Action
			}
		}
	}
	out := make([]Result, 0, len(names))
	for _, name := range names {
		v := verdict[name]
		if v == "" {
			v = "missing"
		}
		out = append(out, Result{Package: pkg, Test: name, Result: v})
	}
	return out, nil
}

// Record is one Mac test run's record file. List is the caller's list file,
// empty for the default list; Error says why a run could not be made and brings no Results.
type Record struct {
	Commit   string    `json:"commit"`
	List     string    `json:"list,omitempty"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished"`
	Results  []Result  `json:"results"`
	Error    string    `json:"error"`
}

// WriteRecord atomically replaces path via a temp file in the same directory
// and a rename, so a failed write leaves the earlier record unchanged; it
// refuses a record that sets Error with results, and writes Started and
// Finished as UTC RFC3339 whole seconds.
func WriteRecord(path string, rec Record) error {
	if rec.Error != "" && len(rec.Results) > 0 {
		return fmt.Errorf("record %s: Error is set with %d result(s); an error record carries no results", path, len(rec.Results))
	}
	rec.Started = rec.Started.UTC().Truncate(time.Second)
	rec.Finished = rec.Finished.UTC().Truncate(time.Second)
	if rec.Results == nil {
		rec.Results = []Result{}
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("encoding record %s: %w", path, err)
	}
	return atomicfile.WriteFile(path, append(data, '\n'), 0o644)
}

// Check reports Mac-only tests omitted from list and listed names with no test in their package; fsys is the module root.
func Check(fsys fs.FS, list string) error {
	pkgs, err := Parse(list)
	if err != nil {
		return err
	}
	listed, want, found := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, p := range pkgs {
		want[p.Dir] = true
		for _, e := range p.Entries {
			listed[p.Dir+" "+e.Name] = true
		}
	}
	var bad []error
	err = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, "_test.go") {
			return err
		}
		src, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		mac := false
		for _, raw := range strings.Split(string(src), "\n") {
			line := strings.TrimSpace(raw)
			if strings.HasPrefix(line, "package ") {
				break
			}
			if constraint.IsGoBuild(line) {
				e, err := constraint.Parse(line)
				if err != nil {
					return fmt.Errorf("%s: %w", p, err)
				}
				mac = requires(e, "darwin", true) || requires(e, "linux", false)
				break
			}
		}
		dir := path.Dir(p)
		if !mac && !want[dir] {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, src, 0)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || !strings.HasPrefix(fd.Name.Name, "Test") || fd.Name.Name == "TestMain" || (len(fd.Name.Name) > 4 && fd.Name.Name[4] >= 'a' && fd.Name.Name[4] <= 'z') {
				continue
			}
			key := dir + " " + fd.Name.Name
			found[key] = true
			if mac && !listed[key] {
				bad = append(bad, errors.New(key+" is Mac-only but not listed"))
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for key := range listed {
		if !found[key] {
			bad = append(bad, errors.New(key+" is listed but does not exist"))
		}
	}
	return errors.Join(bad...)
}

// requires reports whether every build satisfying e sets tag to want.
func requires(e constraint.Expr, tag string, want bool) bool {
	tags := strings.FieldsFunc(e.String(), func(r rune) bool {
		return !strings.ContainsRune("_.0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ", r)
	})
	for bits := 0; bits < 1<<len(tags); bits++ {
		vals := map[string]bool{}
		for i, t := range tags {
			vals[t] = bits&(1<<i) != 0
		}
		if e.Eval(func(t string) bool { return t == tag && !want || t != tag && vals[t] }) {
			return false
		}
	}
	return true
}

// Env creates the scratch directories and a scratch bin holding only a link to
// goBin, and returns the environment for a go command run against them. It
// builds from an empty list, so no variable set on the parent shell reaches
// the go command; a path it cannot create is named in the error.
func Env(scratch, goBin, goCache, goModCache, goEnv string) ([]string, error) {
	if scratch == "" {
		return nil, fmt.Errorf("mactests: scratch directory is empty")
	}
	home, cfg := filepath.Join(scratch, "home"), filepath.Join(scratch, "xdg-config")
	cache, data := filepath.Join(scratch, "xdg-cache"), filepath.Join(scratch, "xdg-data")
	town, tmp, bin := filepath.Join(scratch, "town"), filepath.Join(scratch, "tmp"), filepath.Join(scratch, "bin")
	for _, dir := range []string{home, cfg, cache, data, town, tmp, bin} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("mactests: creating directory %s: %w", dir, err)
		}
	}
	link := filepath.Join(bin, "go")
	if err := os.Symlink(goBin, link); err != nil {
		return nil, fmt.Errorf("mactests: linking go at %s: %w", link, err)
	}
	return []string{
		"HOME=" + home, "XDG_CONFIG_HOME=" + cfg, "XDG_CACHE_HOME=" + cache,
		"XDG_DATA_HOME=" + data, "GT_TOWN_ROOT=" + town, "TMPDIR=" + tmp,
		"KUBECONFIG=/dev/null", "GT_TEST_DOCKER=0",
		"GOCACHE=" + goCache, "GOMODCACHE=" + goModCache, "GOENV=" + goEnv,
		"PATH=" + bin + string(os.PathListSeparator) + "/usr/bin:/bin:/usr/sbin:/sbin",
	}, nil
}

// Runner runs one process in dir with the caller's environment and returns
// its stdout; an error means it did not start or exited non-zero.
type Runner func(ctx context.Context, dir, name string, args ...string) ([]byte, error)

// Checkout clones repoURL into filepath.Join(dir, "repo") when absent, otherwise
// fetches every branch from repoURL into refs/remotes/origin/* (the bare URL
// form would fetch only the remote's HEAD, hiding commits on other branches),
// then checks out commit detached and returns the full sha of HEAD; every git
// command goes through run.
func Checkout(ctx context.Context, dir, repoURL, commit string, run Runner) (string, error) {
	if len(commit) < 4 || len(commit) > 64 || strings.Trim(commit, "0123456789abcdefABCDEF") != "" {
		return "", fmt.Errorf("mactests: commit %q is not a full or abbreviated sha", commit)
	}
	repo := filepath.Join(dir, "repo")
	_, err := os.Stat(repo)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("mactests: stat %s: %w", repo, err)
	}
	if errors.Is(err, fs.ErrNotExist) {
		if _, err := run(ctx, dir, "git", "clone", "--quiet", "--no-checkout", "--", repoURL, repo); err != nil {
			return "", fmt.Errorf("mactests: clone %s into %s: %w", repoURL, repo, err)
		}
	} else if _, err := run(ctx, repo, "git", "fetch", "--quiet", "--prune", "--", repoURL, "+refs/heads/*:refs/remotes/origin/*"); err != nil {
		return "", fmt.Errorf("mactests: fetch %s: %w", repo, err)
	}
	if _, err := run(ctx, repo, "git", "checkout", "--quiet", "--force", "--detach", commit, "--"); err != nil {
		return "", fmt.Errorf("mactests: checkout %s in %s: %w", commit, repo, err)
	}
	out, err := run(ctx, repo, "git", "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("mactests: rev-parse HEAD in %s: %w", repo, err)
	}
	sha := strings.TrimSpace(string(out))
	if (len(sha) == 40 || len(sha) == 64) && strings.Trim(sha, "0123456789abcdef") == "" {
		return sha, nil
	}
	return "", fmt.Errorf("mactests: rev-parse HEAD in %s printed no full sha", repo)
}

// EnvRunner runs one process in dir with exactly env (nil inherits the caller's
// environment), returning its stdout; an error means it did not start or exited non-zero.
type EnvRunner func(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error)

// Run creates dir when it is absent, checks out commit into dir/repo, runs each
// listed package's tests in the scratch environment, writes the record to
// dir/latest.json and reports whether every run entry passed. A matching
// latest.json makes it run nothing only when the call passes no list file and
// the record was written for the default list; a latest.json that is not JSON
// is reported on stderr and replaced by the run, a failure after the start
// writes a record with error set, and the scratch directory is removed either
// way.
func Run(ctx context.Context, commit, repoURL, dir, listFile, goBin string, run EnvRunner) (bool, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, fmt.Errorf("mactests: creating work directory %s: %w", dir, err)
	}
	latest := filepath.Join(dir, "latest.json")
	var old Record
	found := false
	if raw, rerr := os.ReadFile(latest); rerr == nil {
		if jerr := json.Unmarshal(raw, &old); jerr != nil {
			fmt.Fprintf(os.Stderr, "mactests: ignoring record %s that is not JSON: %v\n", latest, jerr)
		} else {
			found = true
		}
	} else if !errors.Is(rerr, fs.ErrNotExist) {
		return false, fmt.Errorf("mactests: reading record %s: %w", latest, rerr)
	}
	if found && old.Error == "" && listFile == "" && old.List == "" && commit != "" && strings.HasPrefix(old.Commit, commit) {
		return allPass(old.Results), nil
	}
	rec := Record{Started: time.Now().UTC(), List: listFile}
	scratch := filepath.Join(dir, "scratch")
	os.RemoveAll(scratch)
	finish := func(err error) (bool, error) {
		os.RemoveAll(scratch)
		rec.Finished = time.Now().UTC()
		if err != nil {
			rec.Results, rec.Error = nil, err.Error()
		}
		if werr := WriteRecord(latest, rec); werr != nil {
			err = errors.Join(err, fmt.Errorf("mactests: writing record: %w", werr))
		}
		return err == nil && allPass(rec.Results), err
	}
	repo := filepath.Join(dir, "repo")
	sha, err := Checkout(ctx, dir, repoURL, commit, func(ctx context.Context, d, name string, args ...string) ([]byte, error) {
		return run(ctx, d, nil, name, args...)
	})
	if err != nil {
		return finish(err)
	}
	rec.Commit = sha
	if !filepath.IsAbs(goBin) {
		return finish(fmt.Errorf("mactests: go binary %q is not an absolute path", goBin))
	}
	if listFile == "" {
		listFile = filepath.Join(repo, "internal/mactests/list.txt")
	}
	data, lerr := os.ReadFile(listFile)
	var pkgs []Package
	if lerr == nil {
		pkgs, lerr = Parse(string(data))
	}
	if lerr != nil {
		return finish(fmt.Errorf("mactests: reading test list %s: %w", listFile, lerr))
	}
	module, err := goModule(repo)
	if err != nil {
		return finish(err)
	}
	out, gerr := run(ctx, repo, nil, goBin, "env", "GOCACHE", "GOMODCACHE", "GOENV")
	vals := strings.Split(strings.TrimSpace(string(out)), "\n")
	if gerr != nil || len(vals) != 3 || vals[0] == "" || vals[1] == "" || vals[2] == "" {
		return finish(fmt.Errorf("mactests: go env: err %v, %d values", gerr, len(vals)))
	}
	env, err := Env(scratch, goBin, vals[0], vals[1], vals[2])
	if err != nil {
		return finish(err)
	}
	for _, p := range pkgs {
		var names []string
		for _, e := range p.Entries {
			if e.Held == "" {
				names = append(names, e.Name)
			}
		}
		if len(names) == 0 {
			continue
		}
		out, runErr := run(ctx, repo, env, goBin, "test", "-json", "-count=1", "-p", "1", "-tags", "integration", "-run", "^("+strings.Join(names, "|")+")$", "./"+p.Dir)
		res, jerr := Judge(module+"/"+p.Dir, names, bytes.NewReader(out))
		if jerr == nil && runErr != nil && !slices.ContainsFunc(res, func(r Result) bool { return r.Result == "fail" }) {
			jerr = fmt.Errorf("exited non-zero and no listed test failed: %w", runErr)
		}
		if jerr != nil {
			return finish(fmt.Errorf("mactests: go test %s: %w", p.Dir, jerr))
		}
		rec.Results = append(rec.Results, res...)
	}
	if len(rec.Results) == 0 {
		return finish(fmt.Errorf("mactests: no run entry in %s", listFile))
	}
	return finish(nil)
}

func allPass(results []Result) bool {
	for _, r := range results {
		if r.Result != "pass" {
			return false
		}
	}
	return true
}

func goModule(repo string) (string, error) {
	path := filepath.Join(repo, "go.mod")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("mactests: reading go.mod: %w", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) > 1 && f[0] == "module" {
			return f[1], nil
		}
	}
	return "", fmt.Errorf("mactests: %s has no module line", path)
}
