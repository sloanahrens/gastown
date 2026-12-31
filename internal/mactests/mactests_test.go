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
