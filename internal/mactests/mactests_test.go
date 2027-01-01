package mactests

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestParse(t *testing.T) {
	t.Parallel()
	const good = "# Mac test list\n\nrun internal/b TestTwo\nheld internal/a TestOne waits on lock file\nrun internal/b TestOne\nrun internal/a TestAlpha\n"
	for _, tc := range []struct {
		name    string
		list    string
		want    []Package
		wantErr string
	}{
		{
			name: "good list is grouped and sorted",
			list: good,
			want: []Package{
				{Dir: "internal/a", Entries: []Entry{{Name: "TestAlpha"}, {Name: "TestOne", Held: "waits on lock file"}}},
				{Dir: "internal/b", Entries: []Entry{{Name: "TestOne"}, {Name: "TestTwo"}}},
			},
		},
		{name: "unknown verb", list: "\n# note\nskip internal/a TestOne\n", wantErr: "line 3"},
		{name: "run missing test name", list: "run internal/a\n", wantErr: "line 1"},
		{name: "run extra field", list: "run internal/a TestOne extra\n", wantErr: "line 1"},
		{name: "held without reason", list: "held internal/a TestOne\n", wantErr: "line 1"},
		{name: "duplicate entry", list: "run internal/a TestOne\nheld internal/a TestOne slow\n", wantErr: "line 2"},
		{name: "test name with pipe", list: "run internal/a TestA|B\n", wantErr: "line 1"},
		{name: "test name with dot", list: "run internal/a TestA.B\n", wantErr: "line 1"},
		{name: "test name without Test prefix", list: "run internal/a Helper\n", wantErr: "line 1"},
		{name: "dir escaping the module", list: "run ../x TestOne\n", wantErr: "line 1"},
		{name: "absolute dir", list: "run /x TestOne\n", wantErr: "line 1"},
		{name: "dot dir", list: "run . TestOne\n", wantErr: "line 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Parse(tc.list)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Parse() error = %v, want error containing %q", err, tc.wantErr)
				}
				if got != nil {
					t.Errorf("Parse() = %+v on error, want nil", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Parse() = %+v, want %+v", got, tc.want)
			}
		})
	}
	t.Run("shipped list parses", func(t *testing.T) {
		t.Parallel()
		data, err := os.ReadFile("list.txt")
		must(t, err)
		if _, err := Parse(string(data)); err != nil {
			t.Errorf("Parse(list.txt) = %v", err)
		}
	})
}

const judgeStream = `{"Action":"run","Package":"p","Test":"TestPass"}
{"Action":"pass","Package":"p","Test":"TestPass"}
{"Action":"run","Package":"p","Test":"TestFail"}
{"Action":"fail","Package":"p","Test":"TestFail"}
{"Action":"run","Package":"p","Test":"TestSkip"}
{"Action":"skip","Package":"p","Test":"TestSkip"}
{"Action":"run","Package":"p","Test":"TestRunOnly"}
{"Action":"run","Package":"q","Test":"TestOther"}
{"Action":"pass","Package":"q","Test":"TestOther"}`

func pResult(test, result string) Result {
	return Result{Package: "p", Test: test, Result: result}
}

func TestJudge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, stream string
		names        []string
		want         []Result
	}{
		{"pass, fail, skip, absent and run only", judgeStream, []string{"TestPass", "TestFail", "TestSkip", "TestAbsent", "TestRunOnly", "TestOther"}, []Result{pResult("TestPass", "pass"), pResult("TestFail", "fail"), pResult("TestSkip", "skip"), pResult("TestAbsent", "missing"), pResult("TestRunOnly", "missing"), pResult("TestOther", "missing")}},
		{"build failure text reads all missing", "# p\np/a.go:1: undefined: x\nFAIL\tp [build failed]\n", []string{"TestPass"}, []Result{pResult("TestPass", "missing")}},
		{"fail beats a later pass", "{\"Action\":\"fail\",\"Package\":\"p\",\"Test\":\"TestX\"}\n{\"Action\":\"pass\",\"Package\":\"p\",\"Test\":\"TestX\"}", []string{"TestX"}, []Result{pResult("TestX", "fail")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Judge("p", tc.names, strings.NewReader(tc.stream))
			if err != nil {
				t.Fatalf("Judge: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Judge = %+v, want %+v", got, tc.want)
			}
		})
	}
}

const wantList = "run internal/polecatimage TestNonLinuxStatFallbacks\nrun internal/procid TestStartTokenUnreadableWithoutReader\nrun internal/binaryinstall TestIntegrationReplaceWithTheRealImmutableFlag\nrun internal/binaryinstall TestIntegrationRunInstallsExecutableAndHoldsItImmutable\nrun internal/gtwrap TestIntegrationInstallExplainsAFlaggedFile\nrun internal/testutil/icuprobe TestIntegrationVerifyCgoIncludePath_FailsLoudOnMissingIcu4c\nrun internal/testutil/icuprobe TestIntegrationVerifyCgoIncludePath_OverrideWinsOverStaleGoEnv\nheld internal/installer TestIntegrationSecurityReadsTheUnlockLineFromStdin changes the user keychain search list; unattended only after the operator has watched one run (hq-9j7ds)"

func TestCheck(t *testing.T) {
	t.Parallel()
	tree := fstest.MapFS{
		"internal/a/portable_test.go": {Data: []byte("//go:build !darwin\n\npackage p\n\nfunc TestPortable(t *testing.T) {}\n")},
		"internal/a/other_test.go":    {Data: []byte("//go:build !linux\n\npackage p\n\nfunc TestUnlistedOther(t *testing.T) {}\n")},
		"internal/b/darwin_test.go":   {Data: []byte("//go:build darwin\n\npackage p\n\nfunc TestUnlistedDarwin(t *testing.T) {}\n")},
		"internal/c/listed_test.go":   {Data: []byte("//go:build linux\n\npackage p\n\nfunc TestListed(t *testing.T) {}\n")},
	}
	root := os.DirFS(filepath.Join("..", ".."))
	data, err := fs.ReadFile(root, "internal/mactests/list.txt")
	if err != nil {
		t.Fatal(err)
	}
	t.Run("list.txt content", func(t *testing.T) {
		t.Parallel()
		if got := strings.TrimSpace(string(data)); got != wantList {
			t.Errorf("list.txt = %q, want %q", got, wantList)
		}
	})
	for _, tc := range []struct {
		name string
		fsys fs.FS
		list string
		want []string
	}{
		{"real tree passes", root, string(data), nil},
		{"unlisted !linux and darwin fail", tree, "run internal/c TestListed\n", []string{"internal/a TestUnlistedOther", "internal/b TestUnlistedDarwin"}},
		{"listed name that does not exist fails", tree, "run internal/a TestUnlistedOther\nrun internal/b TestUnlistedDarwin\nrun internal/c TestMissing\n", []string{"internal/c TestMissing"}},
		{"bad list line", fstest.MapFS{}, "skip a TestX\n", []string{"line 1"}},
		{"unreadable dir", unreadableDir{fstest.MapFS{}}, "", []string{"permission denied"}},
		{"unreadable test file", fstest.MapFS{"a/x_test.go": {Mode: fs.ModeSymlink, Data: []byte("gone")}}, "", []string{"open a/x_test.go"}},
		{"malformed go:build", fstest.MapFS{"a/x_test.go": {Data: []byte("//go:build !linux &&\npackage p\n")}}, "", []string{"a/x_test.go"}},
		{"unparsable source", fstest.MapFS{"a/x_test.go": {Data: []byte("//go:build !linux\npackage p\nfunc TestX( {")}}, "", []string{"a/x_test.go"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := Check(tc.fsys, tc.list)
			if len(tc.want) == 0 && err != nil {
				t.Errorf("Check() = %v, want nil", err)
			}
			for _, w := range tc.want {
				if err == nil || !strings.Contains(err.Error(), w) {
					t.Errorf("Check() error = %v, want it to contain %q", err, w)
				}
			}
		})
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("stream broke") }

func TestJudgeReturnsStreamError(t *testing.T) {
	t.Parallel()
	if _, err := Judge("p", []string{"TestX"}, errReader{}); err == nil || !strings.Contains(err.Error(), "stream broke") {
		t.Fatalf("Judge error = %v, want stream broke", err)
	}
}

func TestRecordRoundTrip(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "record.json")
	at := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	in := Record{Commit: "abc123", Started: at.In(time.FixedZone("X", 3600)).Add(500 * time.Millisecond), Finished: at.Add(time.Minute), Results: []Result{{Package: "p", Test: "TestPass", Result: "pass"}}}
	want := in
	want.Started = at
	if err := WriteRecord(path, in); err != nil {
		t.Fatalf("WriteRecord: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got Record
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("record is not JSON: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read back %+v, want %+v", got, want)
	}
	if wantJSON := `{"commit":"abc123","started":"2026-12-31T10:00:00Z","finished":"2026-12-31T10:01:00Z","results":[{"package":"p","test":"TestPass","result":"pass"}],"error":""}` + "\n"; string(raw) != wantJSON {
		t.Errorf("record JSON = %q, want %q", raw, wantJSON)
	}
	errPath := filepath.Join(t.TempDir(), "error.json")
	if err := WriteRecord(errPath, Record{Commit: "def456", Started: at, Finished: at, Error: "go test did not run"}); err != nil {
		t.Fatalf("WriteRecord error record: %v", err)
	}
	if errRaw, err := os.ReadFile(errPath); err != nil || !strings.Contains(string(errRaw), `"results":[]`) || !strings.Contains(string(errRaw), `"error":"go test did not run"`) {
		t.Errorf("error record = %s (%v), want empty results array and error", errRaw, err)
	}
}

func TestWriteRecordFailureLeavesEarlierRecordUnchanged(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "record.json")
	at := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	earlier := Record{Commit: "abc123", Started: at, Finished: at, Results: []Result{{Package: "p", Test: "TestPass", Result: "pass"}}}
	if err := WriteRecord(path, earlier); err != nil {
		t.Fatalf("WriteRecord: %v", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	bad := earlier
	bad.Started = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := WriteRecord(path, bad); err == nil {
		t.Fatal("writing a time outside RFC3339 years: no error")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("earlier record changed from %s to %s", before, after)
	}
}

func TestWriteRecordRefusesErrorWithResults(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "record.json")
	rec := Record{Commit: "abc123", Error: "go test did not run", Results: []Result{{Package: "p", Test: "TestPass", Result: "fail"}}}
	if err := WriteRecord(path, rec); err == nil || !strings.Contains(err.Error(), "no results") {
		t.Fatalf("WriteRecord() error = %v, want refusal", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("refused write left a file at %s: %v", path, err)
	}
}

type unreadableDir struct{ fstest.MapFS }

func (unreadableDir) ReadDir(string) ([]fs.DirEntry, error) { return nil, fs.ErrPermission }

// TestEnvBuildsFromNothing pins that Env starts from an empty list: the
// parent's GT_X, BD_ACTOR, BEADS_DIR, KUBECONFIG and HOME do not reach the
// result, and only the listed names are set.
//
//testpolicy:allow parallel — t.Setenv sets the fake parent shared by the process
func TestEnvBuildsFromNothing(t *testing.T) {
	scratch := t.TempDir()
	for _, kv := range [][2]string{
		{"GT_X", "parent"}, {"BD_ACTOR", "parent"}, {"BEADS_DIR", "/parent/.beads"},
		{"KUBECONFIG", "/parent/kubeconfig"}, {"HOME", "/parent/home"},
	} {
		//testpolicy:allow no-env — the fake parent environment is the input under test
		t.Setenv(kv[0], kv[1])
	}
	goBin := filepath.Join(scratch, "goroot", "go")
	goVals := []string{filepath.Join(scratch, "gocache"), filepath.Join(scratch, "gomodcache"), filepath.Join(scratch, "goenv")}
	result, err := Env(scratch, goBin, goVals[0], goVals[1], goVals[2])
	if err != nil {
		t.Fatalf("Env: %v", err)
	}
	got := map[string]string{}
	for _, e := range result {
		name, val, ok := strings.Cut(e, "=")
		if _, dup := got[name]; !ok || dup {
			t.Fatalf("bad or duplicate environment entry %q", e)
		}
		got[name] = val
	}
	names := make([]string, 0, len(got))
	for name := range got {
		names = append(names, name)
	}
	slices.Sort(names)
	wantNames := []string{"GOCACHE", "GOENV", "GOMODCACHE", "GT_TEST_DOCKER", "GT_TOWN_ROOT", "HOME", "KUBECONFIG", "PATH", "TMPDIR", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME"}
	if !slices.Equal(names, wantNames) {
		t.Errorf("environment names = %v, want exactly %v", names, wantNames)
	}
	if got["KUBECONFIG"] != "/dev/null" || got["GT_TEST_DOCKER"] != "0" || got["GOCACHE"] != goVals[0] || got["GOMODCACHE"] != goVals[1] || got["GOENV"] != goVals[2] {
		t.Errorf("fixed values = KUBECONFIG %q GT_TEST_DOCKER %q GOCACHE %q GOMODCACHE %q GOENV %q", got["KUBECONFIG"], got["GT_TEST_DOCKER"], got["GOCACHE"], got["GOMODCACHE"], got["GOENV"])
	}
	under := func(p string) bool {
		rel, err := filepath.Rel(scratch, p)
		return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
	}
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "GT_TOWN_ROOT", "TMPDIR"} {
		p := got[name]
		fi, err := os.Stat(p)
		if !under(p) || err != nil || !fi.IsDir() {
			t.Errorf("%s = %q is not a directory under scratch %q: stat %v", name, p, scratch, err)
		}
	}
	parts := strings.Split(got["PATH"], string(os.PathListSeparator))
	wantTail := []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"}
	if len(parts) != len(wantTail)+1 || !under(parts[0]) || !slices.Equal(parts[1:], wantTail) {
		t.Fatalf("PATH = %q; want a scratch bin then %v", got["PATH"], wantTail)
	}
	entries, err := os.ReadDir(parts[0])
	if err != nil {
		t.Fatalf("reading scratch bin: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "go" {
		t.Fatalf("scratch bin = %v; want only the go link, no gt or bd", entries)
	}
	if target, err := os.Readlink(filepath.Join(parts[0], "go")); err != nil || target != goBin {
		t.Errorf("go link target = %q, %v; want %q", target, err, goBin)
	}
}

func TestEnvRefusesPathsItCannotCreate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, blocker, want string
	}{
		{"empty scratch", "", "scratch directory is empty"},
		{"directory blocked by a file", "home", "home"},
		{"link already exists", "bin/go", "bin/go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			scratch := t.TempDir()
			scratchArg, want := scratch, filepath.Join(scratch, tc.want)
			if tc.blocker == "" {
				scratchArg, want = "", tc.want
			} else {
				p := filepath.Join(scratch, tc.blocker)
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			result, err := Env(scratchArg, "/go", filepath.Join(scratch, "gocache"), filepath.Join(scratch, "gomodcache"), filepath.Join(scratch, "goenv"))
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Env() = _, %v; want error naming %q", err, want)
			}
			if result != nil {
				t.Errorf("Env() = %d entries on error, want nil", len(result))
			}
		})
	}
}

var errGitFailed = errors.New("git failed")

func TestCheckout(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	const url = "https://example.test/o.git"
	for _, tc := range []struct {
		name     string
		present  bool
		blocked  bool
		fail     string
		commit   string
		reply    string
		want     string
		contains string
	}{
		{"absent clones", false, false, "", "abc1234", sha + "\n", "", ""},
		{"present fetches", true, false, "", "abc1234", sha + "\n", "", ""},
		{"clone fails", false, false, "clone", "abc1234", sha + "\n", "mactests: clone ", ""},
		{"fetch fails", true, false, "fetch", "abc1234", sha + "\n", "mactests: fetch ", ""},
		{"checkout fails", true, false, "checkout", "abc1234", sha + "\n", "mactests: checkout ", ""},
		{"rev-parse fails", true, false, "rev-parse", "abc1234", sha + "\n", "mactests: rev-parse HEAD ", ""},
		{"non-sha commit", false, false, "", "origin/main", sha + "\n", `mactests: commit "origin/main" is not`, ""},
		{"stat error", false, true, "", "abc1234", sha + "\n", "mactests: stat ", ""},
		{"empty rev-parse", true, false, "", "abc1234", "\n", "mactests: rev-parse HEAD ", "printed no full sha"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if tc.blocked {
				dir = filepath.Join(dir, strings.Repeat("a", 5000))
			}
			repo := filepath.Join(dir, "repo")
			if tc.present {
				if err := os.Mkdir(repo, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			var calls [][]string
			run := func(_ context.Context, cdir, name string, args ...string) ([]byte, error) {
				calls = append(calls, append([]string{cdir, name}, args...))
				if args[0] == tc.fail {
					return nil, errGitFailed
				}
				if args[0] == "rev-parse" {
					return []byte(tc.reply), nil
				}
				return nil, nil
			}
			got, err := Checkout(context.Background(), dir, url, tc.commit, run)
			if tc.want != "" {
				if err == nil || got != "" || !strings.HasPrefix(err.Error(), tc.want) ||
					(tc.contains != "" && !strings.Contains(err.Error(), tc.contains)) ||
					(tc.fail != "" && !errors.Is(err, errGitFailed)) {
					t.Fatalf("Checkout() = %q, %v; want error with prefix %q", got, err, tc.want)
				}
				return
			}
			if err != nil || got != sha {
				t.Fatalf("Checkout() = %q, %v; want %q", got, err, sha)
			}
			want := [][]string{{dir, "git", "clone", "--quiet", "--no-checkout", "--", url, repo}}
			if tc.present {
				want[0] = []string{repo, "git", "fetch", "--quiet", "--prune", "--", url, "+refs/heads/*:refs/remotes/origin/*"}
			}
			want = append(want,
				[]string{repo, "git", "checkout", "--quiet", "--force", "--detach", "abc1234", "--"},
				[]string{repo, "git", "rev-parse", "HEAD"},
			)
			if !reflect.DeepEqual(calls, want) {
				t.Fatalf("calls = %q; want %q", calls, want)
			}
		})
	}
}

const runSHA = "0123456789abcdef0123456789abcdef01234567"

// fakeRunner scripts Run's processes: git fails gitFail, env answers goEnv, test prints a pass stream; failTest fails its first name, silent returns nothing and an error, passNonZero exits non-zero with every name passing, and dropFirst exits non-zero with the first name's line left out.
type fakeRunner struct {
	gitFail     string
	goEnv       string
	goEnvErr    error
	failTest    bool
	silent      bool
	passNonZero bool
	dropFirst   bool
	gitCalls    int
	envCalls    int
	goTests     [][]string
	goEnvs      [][]string
}

func (f *fakeRunner) run(_ context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
	if args[0] == "env" {
		f.envCalls++
		return []byte(f.goEnv), f.goEnvErr
	}
	if args[0] == "test" {
		f.goTests = append(f.goTests, append([]string{dir, name}, args...))
		f.goEnvs = append(f.goEnvs, env)
		if f.silent {
			return nil, errGitFailed
		}
		pattern, pkg := args[len(args)-2], args[len(args)-1]
		var b strings.Builder
		for i, n := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(pattern, "^("), ")$"), "|") {
			if f.dropFirst && i == 0 {
				continue
			}
			action := "pass"
			if f.failTest && i == 0 {
				action = "fail"
			}
			b.WriteString(`{"Action":"` + action + `","Package":"example.com/m/` + strings.TrimPrefix(pkg, "./") + `","Test":"` + n + `"}` + "\n")
		}
		if f.failTest || f.passNonZero || f.dropFirst {
			return []byte(b.String()), errGitFailed
		}
		return []byte(b.String()), nil
	}
	f.gitCalls++
	if args[0] == "rev-parse" {
		return []byte(runSHA + "\n"), nil
	}
	if args[0] == f.gitFail {
		return nil, errGitFailed
	}
	return nil, nil
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func writeRunRepo(t *testing.T, dir, gomod, list string) {
	t.Helper()
	repo := filepath.Join(dir, "repo")
	must(t, os.MkdirAll(filepath.Join(repo, "internal/mactests"), 0o700))
	for path, content := range map[string]string{filepath.Join(repo, "go.mod"): gomod, filepath.Join(repo, "internal/mactests/list.txt"): list} {
		if content != "" {
			must(t, os.WriteFile(path, []byte(content), 0o600))
		}
	}
}

func readRunRecord(t *testing.T, dir string) Record {
	t.Helper()
	var rec Record
	raw, err := os.ReadFile(filepath.Join(dir, "latest.json"))
	if err == nil {
		err = json.Unmarshal(raw, &rec)
	}
	must(t, err)
	return rec
}

// TestRunGoTestCalls pins the go test commands and the environment Env builds,
// which holds no value of the parent's GT_X, BEADS_DIR, KUBECONFIG or HOME; it
// is written before Run exists.
//
//testpolicy:allow parallel — t.Setenv sets the fake parent shared by the process
func TestRunGoTestCalls(t *testing.T) {
	parent := map[string]string{"GT_X": "parent-gt", "BEADS_DIR": "/parent/beads", "KUBECONFIG": "/parent/kube", "HOME": "/parent/home"}
	for k, v := range parent {
		//testpolicy:allow no-env — the fake parent environment is the input under test
		t.Setenv(k, v)
	}
	dir := t.TempDir()
	writeRunRepo(t, dir, "module example.com/m\n", "run internal/b TestTwo\nrun internal/a TestOne\nheld internal/a TestHeld holds the lock\nrun internal/a TestAlpha\nheld internal/c TestHeldOnly held\n")
	f := &fakeRunner{goEnv: "cache\nmodcache\ngoenv\n"}
	ok, err := Run(context.Background(), runSHA[:7], "https://example.test/o.git", dir, "", "/goroot/bin/go", f.run)
	if err != nil || !ok {
		t.Fatalf("Run() = %v, %v; want true, nil", ok, err)
	}
	repo := filepath.Join(dir, "repo")
	wantArgs := [][]string{
		{repo, "/goroot/bin/go", "test", "-json", "-count=1", "-p", "1", "-tags", "integration", "-run", "^(TestAlpha|TestOne)$", "./internal/a"},
		{repo, "/goroot/bin/go", "test", "-json", "-count=1", "-p", "1", "-tags", "integration", "-run", "^(TestTwo)$", "./internal/b"},
	}
	if f.envCalls != 1 || len(f.goTests) != len(wantArgs) {
		t.Fatalf("go env calls = %d, go test calls = %d; want 1 and %d", f.envCalls, len(f.goTests), len(wantArgs))
	}
	scratch := filepath.Join(dir, "scratch")
	wantEnv := []string{"HOME=" + scratch + "/home", "XDG_CONFIG_HOME=" + scratch + "/xdg-config", "XDG_CACHE_HOME=" + scratch + "/xdg-cache", "XDG_DATA_HOME=" + scratch + "/xdg-data", "GT_TOWN_ROOT=" + scratch + "/town", "TMPDIR=" + scratch + "/tmp", "KUBECONFIG=/dev/null", "GT_TEST_DOCKER=0", "GOCACHE=cache", "GOMODCACHE=modcache", "GOENV=goenv", "PATH=" + scratch + "/bin:/usr/bin:/bin:/usr/sbin:/sbin"}
	for i, args := range f.goTests {
		if !slices.Equal(args, wantArgs[i]) {
			t.Errorf("go test call %d = %q, want %q", i, args, wantArgs[i])
		}
		if vars := f.goEnvs[i]; !slices.Equal(vars, wantEnv) {
			t.Errorf("call %d environment = %q, want %q", i, vars, wantEnv)
		}
	}
	if rec := readRunRecord(t, dir); rec.Commit != runSHA || rec.List != "" || rec.Error != "" || len(rec.Results) != 3 || !allPass(rec.Results) {
		t.Errorf("record = %+v; want commit %s, no error and 3 passing results", rec, runSHA)
	}
}

func TestRunCases(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	const mod = "module example.com/m\n"
	const list = "run internal/a TestAlpha\n"
	const bin = "/goroot/bin/go"
	const goEnvOK = "cache\nmodcache\ngoenv\n"
	for _, tc := range []struct {
		name    string
		goMod   string
		list    string
		record  *Record
		raw     string
		fake    fakeRunner
		commit  string
		goBin   string
		wantErr string
		wantOK  bool
	}{
		{"recorded commit runs nothing", "", "", &Record{Commit: runSHA, Started: at, Finished: at, Results: []Result{{Package: "p", Test: "T", Result: "pass"}}}, "", fakeRunner{}, runSHA[:10], bin, "", true},
		{"failed checkout writes an error record", mod, list, nil, "", fakeRunner{gitFail: "checkout"}, runSHA[:7], bin, "mactests: checkout", false},
		{"failing test writes a fail result and removes scratch", mod, list, nil, "", fakeRunner{failTest: true, goEnv: goEnvOK}, runSHA[:7], bin, "", false},
		{"go test start failure writes an error record", mod, list, nil, "", fakeRunner{silent: true, goEnv: goEnvOK}, runSHA[:7], bin, "mactests: go test", false},
		{"all pass with a non-zero exit writes an error record", mod, list, nil, "", fakeRunner{passNonZero: true, goEnv: goEnvOK}, runSHA[:7], bin, "no listed test failed", false},
		{"missing name with a non-zero exit writes an error record", mod, "run internal/a TestAlpha\nrun internal/a TestBeta\n", nil, "", fakeRunner{dropFirst: true, goEnv: goEnvOK}, runSHA[:7], bin, "no listed test failed", false},
		{"held-only list writes an error record", mod, "held internal/a TestHeld held\n", nil, "", fakeRunner{goEnv: goEnvOK}, runSHA[:7], bin, "no run entry", false},
		{"relative go binary writes an error record", mod, list, nil, "", fakeRunner{}, runSHA[:7], "go", "not an absolute path", false},
		{"go env failure writes an error record", mod, list, nil, "", fakeRunner{goEnvErr: errGitFailed}, runSHA[:7], bin, "mactests: go env", false},
		{"short go env output writes an error record", mod, list, nil, "", fakeRunner{goEnv: "cache\nmodcache\n"}, runSHA[:7], bin, "go env", false},
		{"empty go env value writes an error record", mod, list, nil, "", fakeRunner{goEnv: "cache\n\nmodcache"}, runSHA[:7], bin, "go env", false},
		{"missing list writes an error record", mod, "", nil, "", fakeRunner{}, runSHA[:7], bin, "test list", false},
		{"bad list writes an error record", mod, "skip internal/a TestX\n", nil, "", fakeRunner{}, runSHA[:7], bin, "test list", false},
		{"missing go.mod writes an error record", "", list, nil, "", fakeRunner{}, runSHA[:7], bin, "reading go.mod", false},
		{"go.mod without module writes an error record", "go 1.26\n", list, nil, "", fakeRunner{}, runSHA[:7], bin, "no module line", false},
		{"env failure writes an error record", mod, list, nil, "", fakeRunner{goEnv: goEnvOK}, runSHA[:7], "/\x00", "linking go", false},
		{"empty commit does not match the record", mod, list, &Record{Commit: runSHA, Started: at, Finished: at}, "", fakeRunner{}, "", bin, "commit", false},
		{"record with error reruns", mod, list, &Record{Commit: runSHA, Started: at, Finished: at, Error: "old"}, "", fakeRunner{gitFail: "checkout"}, runSHA[:7], bin, "mactests: checkout", false},
		{"record for another commit reruns", mod, list, &Record{Commit: strings.Repeat("f", 40), Started: at, Finished: at}, "", fakeRunner{gitFail: "checkout"}, runSHA[:7], bin, "mactests: checkout", false},
		{"malformed record is replaced by a run", mod, list, nil, "{", fakeRunner{failTest: true, goEnv: goEnvOK}, runSHA[:7], bin, "", false},
		{"record with a caller list reruns for a default call", mod, list, &Record{Commit: runSHA, List: "custom.txt", Started: at, Finished: at}, "", fakeRunner{gitFail: "checkout"}, runSHA[:7], bin, "mactests: checkout", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if tc.goMod != "" || tc.list != "" {
				writeRunRepo(t, dir, tc.goMod, tc.list)
			}
			latest := filepath.Join(dir, "latest.json")
			if tc.record != nil {
				must(t, WriteRecord(latest, *tc.record))
			}
			if tc.raw != "" {
				must(t, os.WriteFile(latest, []byte(tc.raw), 0o600))
			}
			f := tc.fake
			ok, err := Run(context.Background(), tc.commit, "https://example.test/o.git", dir, "", tc.goBin, f.run)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Run() = %v, %v; want error containing %q", ok, err, tc.wantErr)
				}
				if tc.raw == "" {
					if rec := readRunRecord(t, dir); !strings.Contains(rec.Error, strings.TrimPrefix(tc.wantErr, "mactests: ")) || len(rec.Results) != 0 {
						t.Errorf("record = %+v; want the error and no results", rec)
					}
				}
			} else if err != nil || ok != tc.wantOK {
				t.Fatalf("Run() = %v, %v; want %v, nil", ok, err, tc.wantOK)
			} else if tc.wantOK {
				if f.gitCalls+f.envCalls+len(f.goTests) != 0 {
					t.Errorf("recorded commit started a process")
				}
			} else if rec := readRunRecord(t, dir); rec.Error != "" || len(rec.Results) == 0 || allPass(rec.Results) {
				t.Errorf("record = %+v; want no error and a failing result", rec)
			}
			if _, err := os.Stat(filepath.Join(dir, "scratch")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("scratch after run: %v, want removed", err)
			}
		})
	}
}

func TestRunRecordsCallerList(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeRunRepo(t, dir, "module example.com/m\n", "run internal/a TestAlpha\n")
	listFile := filepath.Join(dir, "custom.txt")
	must(t, os.WriteFile(listFile, []byte("run internal/a TestAlpha\n"), 0o600))
	f := &fakeRunner{goEnv: "cache\nmodcache\ngoenv\n"}
	ok, err := Run(context.Background(), runSHA[:7], "https://example.test/o.git", dir, listFile, "/goroot/bin/go", f.run)
	if err != nil || !ok {
		t.Fatalf("Run() = %v, %v; want true, nil", ok, err)
	}
	if rec := readRunRecord(t, dir); rec.List != listFile {
		t.Errorf("record List = %q, want %q", rec.List, listFile)
	}
	again := &fakeRunner{goEnv: "cache\nmodcache\ngoenv\n", gitFail: "checkout"}
	if _, err := Run(context.Background(), runSHA[:7], "https://example.test/o.git", dir, "", "/goroot/bin/go", again.run); err == nil || !strings.Contains(err.Error(), "mactests: checkout") {
		t.Fatalf("default call after a caller-list record: error = %v, want a rerun failing checkout", err)
	}
}

func TestRunDirectoryRecordIsAnError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeRunRepo(t, dir, "module example.com/m\n", "run internal/a TestAlpha\n")
	must(t, os.Mkdir(filepath.Join(dir, "latest.json"), 0o700))
	f := &fakeRunner{}
	if _, err := Run(context.Background(), runSHA[:7], "https://example.test/o.git", dir, "", "/goroot/bin/go", f.run); err == nil || !strings.Contains(err.Error(), "reading record") {
		t.Fatalf("Run() error = %v, want reading record", err)
	}
	if f.gitCalls+f.envCalls+len(f.goTests) != 0 {
		t.Errorf("an unreadable record started a process")
	}
}

func TestRunCallerListAlwaysRuns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeRunRepo(t, dir, "module example.com/m\n", "run internal/a TestAlpha\n")
	at := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	must(t, WriteRecord(filepath.Join(dir, "latest.json"), Record{Commit: runSHA, Started: at, Finished: at, Results: []Result{{Package: "example.com/m/internal/a", Test: "TestAlpha", Result: "pass"}}}))
	f := &fakeRunner{gitFail: "checkout"}
	if _, err := Run(context.Background(), runSHA[:7], "https://example.test/o.git", dir, "custom.txt", "/goroot/bin/go", f.run); err == nil || !strings.Contains(err.Error(), "mactests: checkout") {
		t.Fatalf("Run() error = %v, want a rerun failing checkout", err)
	}
}

func TestRunMakesWorkDirectory(t *testing.T) {
	t.Parallel()
	const repoURL = "https://example.test/o.git"
	t.Run("missing directory", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "a", "b")
		f := &fakeRunner{gitFail: "checkout"}
		ok, err := Run(context.Background(), runSHA[:7], repoURL, dir, "", "/goroot/bin/go", f.run)
		if ok || err == nil || !strings.Contains(err.Error(), "mactests: checkout") {
			t.Fatalf("Run() = %v, %v; want false and a checkout error", ok, err)
		}
		if rec := readRunRecord(t, dir); !strings.Contains(rec.Error, "checkout") {
			t.Errorf("record error = %q, want the checkout failure", rec.Error)
		}
	})
	t.Run("regular file", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "file")
		must(t, os.WriteFile(dir, []byte("x"), 0o600))
		f := &fakeRunner{}
		ok, err := Run(context.Background(), runSHA[:7], repoURL, dir, "", "/goroot/bin/go", f.run)
		if ok || err == nil || !strings.Contains(err.Error(), "creating work directory") {
			t.Fatalf("Run() = %v, %v; want false and a creating work directory error", ok, err)
		}
		if n := f.gitCalls + f.envCalls + len(f.goTests); n != 0 {
			t.Errorf("a work directory that cannot be created started %d process(es)", n)
		}
	})
}
