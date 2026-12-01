package forgejoprov

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/forgejotest"
)

// decoyToken is an admin-looking value no run may present. The fake accepts only
// fixtureToken, so a request that carries the decoy is recorded as a violation.
const decoyToken = "decoy-admin-2b8e41"

// The paths a run's admin token file, its home directory and its config dir live at.
// A run reads and writes through the seams below, so none of them exists on disk.
const (
	fixtureAdminFile = "/fixture/admin.env"
	fixtureHomeEnv   = "/fixture/home/forgejo/.env"
	fixtureConfigDir = "/fixture/config/gt"
)

// fixtureFiles is what a run's ReadFile serves: the stand-in admin token file, and the
// file under $HOME that holds a decoy no run may use. Any other path is absent.
var fixtureFiles = map[string]string{
	fixtureAdminFile: "FORGEJO_ADMIN_TOKEN=" + fixtureToken + "\n",
	fixtureHomeEnv:   "FORGEJO_ADMIN_TOKEN=" + decoyToken + "\n",
}

// fixtureTokenFile is the token file a run writes for a role.
func fixtureTokenFile(role string) string {
	return fixtureConfigDir + "/forgejo-" + role + ".env"
}

// baseEnv is the environment a run starts from: the fake's API root, the stand-in admin
// token file, and a config dir and home under the fixture paths. A test names only what
// it changes, and an empty value is an unset variable.
func baseEnv() map[string]string {
	return map[string]string{
		"FORGEJO_API_URL":   forgejotest.APIRoot + forgejotest.APIPath,
		"FORGEJO_ADMIN_ENV": fixtureAdminFile,
		"XDG_CONFIG_HOME":   "/fixture/config",
		"HOME":              "/fixture/home",
	}
}

// runResult is what one run left behind: its exit code, the progress lines it logged,
// and the paths it asked the admin token reader for.
type runResult struct {
	code  int
	logs  string
	reads []string
}

// shown is the logs as a failure message may quote them: every secret value a test
// holds is replaced by its name, so a failing assertion is safe to paste into a bead
// even when a token reached the output.
func (r runResult) shown() string {
	return redactKnown(r.logs)
}

// redactKnown replaces each known secret value in text with its name in angle brackets.
func redactKnown(text string) string {
	for _, s := range []namedSecret{
		{"admin token", fixtureToken},
		{"decoy token", decoyToken},
		{"minted token", mintedSecret},
	} {
		text = strings.ReplaceAll(text, s.value, "<"+s.name+">")
	}
	return text
}

// runProvisioning parses args with env as the environment, then runs the command through
// Run, sending its requests through rt (the fake, or a transport that fails one route) and
// writing its token files into files. No request leaves the process.
func runProvisioning(t *testing.T, rt http.RoundTripper, files *memFiles, env map[string]string, args ...string) runResult {
	t.Helper()
	return runProvisioningCtx(context.Background(), t, rt, files, env, args...)
}

// runProvisioningCtx is runProvisioning under ctx, so a test can cancel the run.
func runProvisioningCtx(ctx context.Context, t *testing.T, rt http.RoundTripper, files *memFiles, env map[string]string, args ...string) runResult {
	t.Helper()
	merged := baseEnv()
	maps.Copy(merged, env)
	getenv := func(name string) string { return merged[name] }
	opts, err := Parse(args, getenv)
	if err != nil {
		t.Fatalf("Parse(%v) = %v, want the command line accepted", args, err)
	}
	// A run with a repository reads the workflow-file hook list; a test that names none
	// gets a neutral one, so the list is a fixture, not a missing file.
	if _, ok := files.files[DefaultWorkflowList]; !ok {
		files.seed(DefaultWorkflowList, "forge/other\n", 0o640)
	}
	var reads []string
	readFile := func(path string) ([]byte, error) {
		reads = append(reads, path)
		if data, ok := fixtureFiles[path]; ok {
			return []byte(data), nil
		}
		return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
	}
	var logs strings.Builder
	code := Run(ctx, opts, Env{
		Getenv:   getenv,
		ReadFile: readFile,
		Log:      &logs,
		HTTP:     &http.Client{Transport: rt},
		Files:    files,
		Random:   &countingRandom{},
		// The list is an in-memory fixture, so its lock is taken in memory too.
		ListLock: (&listLock{}).lock,
	})
	return runResult{code: code, logs: logs.String(), reads: reads}
}

// tokenFileCount counts the files a run wrote other than the workflow-file hook list: a
// run with a repository appends to that list, which is not a token file.
func tokenFileCount(files *memFiles) int {
	n := 0
	for path := range files.files {
		if path != DefaultWorkflowList {
			n++
		}
	}
	return n
}

// holdDriftedMain creates the main rule on protectionRepo with a gate context that is
// not the one a run requires, so the run finds it drifted and patches it.
func holdDriftedMain(t *testing.T, f *forgejotest.Fake) {
	t.Helper()
	body := forgejotest.JSONBody(forgejotest.RuleBody(fixtureMainRule, nil))
	if status, _ := f.Call(t, http.MethodPost, "/repos/"+protectionRepo+"/branch_protections", body); status != http.StatusCreated {
		t.Fatalf("create the drifted %s rule: status %d, want 201", fixtureMainRule, status)
	}
}

// failingRoute answers the requests whose escaped path holds match with status, and passes
// every other request on to next. A non-empty method limits it to that method, so a test can
// fail one write without failing the read before it. It is how a test makes one request fail:
// the fake answers only the statuses the live server gives on the routes it models.
type failingRoute struct {
	next   http.RoundTripper
	match  string
	method string
	status int
}

// RoundTrip answers a matching request with the failing status and a fixed body.
func (r failingRoute) RoundTrip(req *http.Request) (*http.Response, error) {
	if !strings.Contains(req.URL.EscapedPath(), r.match) || (r.method != "" && req.Method != r.method) {
		return r.next.RoundTrip(req)
	}
	return &http.Response{
		Status:     fmt.Sprintf("%d %s", r.status, http.StatusText(r.status)),
		StatusCode: r.status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"message":"internal failure"}`)),
		Request:    req,
	}, nil
}

// ctxRoute serves requests through next and honors the request context the way
// net/http's transport does: a request whose context is already done is refused
// before it reaches next. It calls cancel while handling the cancelAfter-th request, and
// that request is still served; the next request then finds the context done and is
// refused. That is how a test cancels the run between two requests; a nil cancel never
// does.
type ctxRoute struct {
	next        http.RoundTripper
	cancelAfter int
	cancel      context.CancelFunc
	served      int
}

// RoundTrip refuses a request under a done context, and otherwise serves it through next.
func (c *ctxRoute) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	c.served++
	if c.cancel != nil && c.served == c.cancelAfter {
		c.cancel()
	}
	return c.next.RoundTrip(req)
}

// namedSecret is a value a run must never print, with the name a failure message
// uses for it in place of the value.
type namedSecret struct {
	name  string
	value string
}

// leakReport says where the first secret that output holds sits: its name, the byte
// offset of its first match and the length of output. It never quotes output, since
// output is what may hold the secret and a failure message gets pasted into a bead.
// It returns "" when output holds none of the secrets.
func leakReport(output string, secrets []namedSecret) string {
	for _, s := range secrets {
		if s.value == "" {
			continue
		}
		if at := strings.Index(output, s.value); at >= 0 {
			return fmt.Sprintf("output holds the %s at byte %d of %d (output not quoted)", s.name, at, len(output))
		}
	}
	return ""
}

// nonGET returns the calls that were not reads.
func nonGET(calls []forgejotest.LoggedCall) []forgejotest.LoggedCall {
	var out []forgejotest.LoggedCall
	for _, c := range calls {
		if c.Method != http.MethodGet {
			out = append(out, c)
		}
	}
	return out
}

// countCalls counts the calls with the method whose escaped path holds pathPart.
func countCalls(calls []forgejotest.LoggedCall, method, pathPart string) int {
	n := 0
	for _, c := range calls {
		if c.Method == method && strings.Contains(c.Path, pathPart) {
			n++
		}
	}
	return n
}

// mintedValues returns every token value the fake minted, so a test can search output
// for any of them.
func mintedValues(f *forgejotest.Fake) []string {
	return f.MintedValues()
}

// TestRunFirstThenSecondRunIsIdempotent: the first run creates the bots, their tokens and
// the protection; the second, against the same state, sends no write and rewrites no
// token file.
func TestRunFirstThenSecondRunIsIdempotent(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	files := newMemFiles()

	first := runProvisioning(t, f, files, nil, "--repo", protectionRepo)
	if first.code != ExitOK {
		t.Fatalf("first run = %d, want %d (logs: %s)", first.code, ExitOK, first.shown())
	}
	if !strings.Contains(first.logs, "no bot-viewer user; skipping its read grant on acme/rig") {
		t.Errorf("first run logs = %q, want the missing viewer notice", first.shown())
	}
	if got := tokenFileCount(files); got != 3 {
		t.Fatalf("first run wrote %d files, want the three role token files", got)
	}
	tokens := maps.Clone(files.files)

	before := len(f.CallLog())
	second := runProvisioning(t, f, files, nil, "--repo", protectionRepo)
	if second.code != ExitOK {
		t.Fatalf("second run = %d, want %d (logs: %s)", second.code, ExitOK, second.shown())
	}
	if writes := nonGET(f.CallLog()[before:]); len(writes) != 0 {
		t.Errorf("second run sent writes %v, want none", writes)
	}
	for path, data := range tokens {
		if !bytes.Equal(files.files[path], data) {
			t.Errorf("second run rewrote %s", path)
		}
	}
	for _, want := range []string{"bot-polecat already has write access to acme/rig", "branch protection main on acme/rig is already set"} {
		if !strings.Contains(second.logs, want) {
			t.Errorf("second run logs = %q, want %q", second.shown(), want)
		}
	}
}

// TestRunOverAnExistingViewerBot: with the viewer bot present, the run grants it read on
// the repository, mints it no token, and a repeat sends no collaborator write.
func TestRunOverAnExistingViewerBot(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.ViewerExists = true
	f.AddRepo(protectionRepo)
	files := newMemFiles()

	first := runProvisioning(t, f, files, nil, "--repo", protectionRepo)
	if first.code != ExitOK {
		t.Fatalf("first run = %d, want %d (logs: %s)", first.code, ExitOK, first.shown())
	}
	if got := f.Permission(protectionRepo, "bot-viewer"); got != permissionRead {
		t.Errorf("viewer permission = %q, want %q", got, permissionRead)
	}
	if !strings.Contains(first.logs, "granted bot-viewer read access to acme/rig") {
		t.Errorf("first run logs = %q, want the viewer grant", first.shown())
	}
	if _, ok := files.files[fixtureTokenFile("viewer")]; ok {
		t.Errorf("viewer token file written, want none: the viewer grant mints no token")
	}

	before := len(f.CallLog())
	second := runProvisioning(t, f, files, nil, "--repo", protectionRepo)
	if second.code != ExitOK {
		t.Fatalf("second run = %d, want %d (logs: %s)", second.code, ExitOK, second.shown())
	}
	if writes := nonGET(f.CallLog()[before:]); len(writes) != 0 {
		t.Errorf("second run sent writes %v, want none", writes)
	}
	if !strings.Contains(second.logs, "bot-viewer already has read access to acme/rig") {
		t.Errorf("second run logs = %q, want the viewer grant held", second.shown())
	}
}

// TestRunDriftIsRefused: a main rule that is neither closed nor final stops the run before
// any grant, so a provision never grants access over a rule that leaves main open.
func TestRunDriftIsRefused(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	holdDriftedMain(t, f)
	before := len(f.CallLog())

	res := runProvisioning(t, f, newMemFiles(), nil, "--repo", protectionRepo)
	if res.code != ExitFailure {
		t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitFailure, res.shown())
	}
	if !strings.Contains(res.logs, "branch protection main on acme/rig is neither closed nor final") {
		t.Errorf("logs = %q, want the refusal to name the rule", res.shown())
	}
	calls := f.CallLog()[before:]
	for _, method := range []string{http.MethodPost, http.MethodPatch, http.MethodDelete} {
		if got := countCalls(calls, method, "/branch_protections"); got != 0 {
			t.Errorf("%s branch protection calls = %d, want 0: the existing rule is left alone", method, got)
		}
	}
	if got := countCalls(calls, http.MethodPut, "/collaborators/"); got != 0 {
		t.Errorf("collaborator grants = %d, want 0: the run stopped before any grant", got)
	}
}

// TestRunRemovesCandidateBranchRule: a land/* rule left by an earlier cutover is deleted
// through its encoded name, and main is created, not touched.
func TestRunRemovesCandidateBranchRule(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.ProtectedLandBranch = true
	f.AddRepo(protectionRepo)

	res := runProvisioning(t, f, newMemFiles(), nil, "--repo", protectionRepo)
	if res.code != ExitOK {
		t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitOK, res.shown())
	}
	writes := f.Writes()
	if got := countCalls(writes, http.MethodDelete, "/branch_protections/land%2F"); got != 1 {
		t.Errorf("DELETEs of the land/* rule = %d, want 1", got)
	}
	if got := countCalls(writes, http.MethodPost, "/branch_protections"); got != 1 {
		t.Errorf("POSTs of a branch protection = %d, want 1 (main only)", got)
	}
	if !strings.Contains(res.logs, "removed branch protection land/* on acme/rig") {
		t.Errorf("logs = %q, want the removal reported", res.shown())
	}
}

// TestRunRotateReplacesToken: --rotate revokes the previous token of each role by name,
// mints a new one, and the token file holds the new value.
func TestRunRotateReplacesToken(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	files := newMemFiles()
	if first := runProvisioning(t, f, files, nil, "--repo", protectionRepo); first.code != ExitOK {
		t.Fatalf("first run = %d, want %d (logs: %s)", first.code, ExitOK, first.shown())
	}

	before := len(f.CallLog())
	res := runProvisioning(t, f, files, nil, "--repo", protectionRepo, "--rotate")
	if res.code != ExitOK {
		t.Fatalf("rotate run = %d, want %d (logs: %s)", res.code, ExitOK, res.shown())
	}
	calls := f.CallLog()[before:]
	if got := countCalls(calls, http.MethodDelete, "/admin/users/"+fixtureLandingBot+"/tokens/"+DefaultTokenName); got != 1 {
		t.Errorf("DELETEs of the previous landing token = %d, want 1", got)
	}
	if got := countCalls(calls, http.MethodPost, "/tokens"); got != 3 {
		t.Errorf("token mints = %d, want 3", got)
	}
	want := "FORGEJO_TOKEN=" + f.Token(fixtureLandingBot, DefaultTokenName) + "\n"
	if got := string(files.files[fixtureTokenFile("landing")]); !strings.Contains(got, want) {
		t.Errorf("landing token file = %q, want it to hold the new token", got)
	}
}

// TestRunAdminTokenSources: whichever source holds the admin token, the run presents only
// the one the fake accepts, and neither the token nor a decoy reaches the output.
func TestRunAdminTokenSources(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		env  map[string]string
	}{
		{"the broker's token", map[string]string{"GT_AUTH_FORGEJO_TOKEN": fixtureToken, "FORGEJO_ADMIN_ENV": ""}},
		{"both sources, the broker's wins", map[string]string{"GT_AUTH_FORGEJO_TOKEN": fixtureToken, "FORGEJO_ADMIN_TOKEN": decoyToken}},
		{"the override in the environment", map[string]string{"FORGEJO_ADMIN_TOKEN": fixtureToken, "FORGEJO_ADMIN_ENV": ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := forgejotest.New()
			f.AddRepo(protectionRepo)
			res := runProvisioning(t, f, newMemFiles(), tc.env, "--repo", protectionRepo)
			if res.code != ExitOK {
				t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitOK, res.shown())
			}
			if v := f.Violations(); len(v) != 0 {
				t.Errorf("requests without the accepted token: %v", v)
			}
		})
	}
}

// TestRunWithoutAdminToken: a run that names no admin token, or names a file that does not
// exist, fails before any request and says how to get a token.
func TestRunWithoutAdminToken(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		env     map[string]string
		wantLog string
	}{
		{"no admin token file named", map[string]string{"FORGEJO_ADMIN_ENV": ""}, "sudo -u gt-forge gt-approve run " + ProvisionRule},
		{"the admin token file is absent", map[string]string{"FORGEJO_ADMIN_ENV": "/fixture/absent.env"}, "/fixture/absent.env"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := forgejotest.New()
			f.AddRepo(protectionRepo)
			res := runProvisioning(t, f, newMemFiles(), tc.env, "--repo", protectionRepo)
			if res.code != ExitFailure {
				t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitFailure, res.shown())
			}
			if !strings.Contains(res.logs, "no admin token") || !strings.Contains(res.logs, tc.wantLog) {
				t.Errorf("logs = %q, want the no admin token failure naming %q", res.shown(), tc.wantLog)
			}
			if calls := f.CallLog(); len(calls) != 0 {
				t.Errorf("requests sent without a token: %v", calls)
			}
		})
	}
}

// TestRunIgnoresHomeEnvToken: a token in $HOME/forgejo/.env is never read, so with no
// other source the run fails and the decoy stays unread.
func TestRunIgnoresHomeEnvToken(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	res := runProvisioning(t, f, newMemFiles(), map[string]string{"FORGEJO_ADMIN_ENV": ""}, "--repo", protectionRepo)
	if res.code != ExitFailure {
		t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitFailure, res.shown())
	}
	for _, path := range res.reads {
		if path == fixtureHomeEnv {
			t.Errorf("the run read %s, which holds a token it must not use", path)
		}
	}
	if calls := f.CallLog(); len(calls) != 0 {
		t.Errorf("requests sent with the decoy available: %v", calls)
	}
}

// TestRunDryRunSendsNoWriteAndSaysWould: a dry run against an empty fake reports each write
// it would send as a would line, creates no user, writes no token file and sends no write.
func TestRunDryRunSendsNoWriteAndSaysWould(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	files := newMemFiles()

	res := runProvisioning(t, f, files, nil, "--repo", protectionRepo, "--dry-run")
	if res.code != ExitOK {
		t.Fatalf("dry run = %d, want %d (logs: %s)", res.code, ExitOK, res.shown())
	}
	if writes := f.Writes(); len(writes) != 0 {
		t.Errorf("dry run sent writes %v, want none", writes)
	}
	if got := tokenFileCount(files); got != 0 {
		t.Errorf("dry run wrote %d token files, want none", got)
	}
	for _, want := range []string{
		"would create user bot-polecat",
		"would grant bot-polecat write access to acme/rig",
		"would create branch protection main on acme/rig",
		"dry run: no write was sent",
	} {
		if !strings.Contains(res.logs, want) {
			t.Errorf("dry run logs = %q, want %q", res.shown(), want)
		}
	}
}

// TestRunDryRunReportsRemovalAndViewerGrant: over a repository with a candidate-branch
// rule and an existing viewer bot, a dry run says it would remove the rule and grant the
// viewer read, and still sends no write.
func TestRunDryRunReportsRemovalAndViewerGrant(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.ViewerExists = true
	f.ProtectedLandBranch = true
	f.AddRepo(protectionRepo)

	res := runProvisioning(t, f, newMemFiles(), nil, "--repo", protectionRepo, "--dry-run")
	if res.code != ExitOK {
		t.Fatalf("dry run = %d, want %d (logs: %s)", res.code, ExitOK, res.shown())
	}
	if writes := f.Writes(); len(writes) != 0 {
		t.Errorf("dry run sent writes %v, want none", writes)
	}
	for _, want := range []string{
		"would grant bot-viewer read access to acme/rig",
		"would remove branch protection land/* on acme/rig",
	} {
		if !strings.Contains(res.logs, want) {
			t.Errorf("dry run logs = %q, want %q", res.shown(), want)
		}
	}
}

// TestRunSkipTokensSendsNoTokenRequest: --skip-tokens leaves the bots' tokens
// alone and still grants the repository access and the protection rule.
func TestRunSkipTokensSendsNoTokenRequest(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	for _, role := range []string{"polecat", "landing", "registry"} {
		user := DefaultBotPrefix + role
		f.SeedUser(user, user+"@"+DefaultBotEmailDomain)
	}
	files := newMemFiles()

	res := runProvisioning(t, f, files, nil, "--repo", protectionRepo, "--skip-tokens")
	if res.code != ExitOK {
		t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitOK, res.shown())
	}
	calls := f.CallLog()
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		if got := countCalls(calls, method, "/tokens"); got != 0 {
			t.Errorf("%s calls under /tokens = %d, want 0", method, got)
		}
	}
	if got := countCalls(calls, http.MethodPut, "/collaborators/"); got == 0 {
		t.Errorf("collaborator grants = %d, want the repository access still granted", got)
	}
	if got := countCalls(calls, http.MethodPost, "/branch_protections"); got != 1 {
		t.Errorf("branch protection POSTs = %d, want 1", got)
	}
	if got := tokenFileCount(files); got != 0 {
		t.Errorf("run wrote %d token files, want none", got)
	}
}

// TestRunSkipTokensRefusesAMissingBot: --skip-tokens refuses a bot that does not
// exist yet, since its first token would have to be minted; the refusal names
// the bot and no write is sent.
func TestRunSkipTokensRefusesAMissingBot(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	// polecat and landing exist, registry does not: the run gets past the earlier
	// roles without a write and refuses at the missing one.
	for _, role := range []string{"polecat", "landing"} {
		user := DefaultBotPrefix + role
		f.SeedUser(user, user+"@"+DefaultBotEmailDomain)
	}

	res := runProvisioning(t, f, newMemFiles(), nil, "--repo", protectionRepo, "--skip-tokens")
	if res.code != ExitFailure {
		t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitFailure, res.shown())
	}
	if missing := DefaultBotPrefix + "registry"; !strings.Contains(res.logs, missing) {
		t.Errorf("logs = %q, want the missing user %s named", res.shown(), missing)
	}
	if writes := f.Writes(); len(writes) != 0 {
		t.Errorf("run sent writes %v, want none", writes)
	}
	if _, ok := f.UserEmail(DefaultBotPrefix + "registry"); ok {
		t.Errorf("run created %s, want the refusal before any create", DefaultBotPrefix+"registry")
	}
}

// TestRunReleaseSkipTokensGrantsWriteAndMintsNothing: --role release --skip-tokens makes
// bot-release a write collaborator of the repository, and mints and revokes no token,
// since the release bot's token belongs to another account.
func TestRunReleaseSkipTokensGrantsWriteAndMintsNothing(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	user := DefaultBotPrefix + "release"
	f.SeedUser(user, user+"@"+DefaultBotEmailDomain)
	files := newMemFiles()

	res := runProvisioning(t, f, files, nil, "--role", "release", "--skip-tokens", "--repo", protectionRepo)
	if res.code != ExitOK {
		t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitOK, res.shown())
	}
	if got := f.Permission(protectionRepo, user); got != permissionWrite {
		t.Errorf("%s holds %q on %s, want %q", user, got, protectionRepo, permissionWrite)
	}
	calls := f.CallLog()
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		if got := countCalls(calls, method, "/tokens"); got != 0 {
			t.Errorf("%s calls under /tokens = %d, want 0", method, got)
		}
	}
	if got := tokenFileCount(files); got != 0 {
		t.Errorf("run wrote %d token files, want none", got)
	}
}

// TestRunReleaseWithoutSkipTokensRefuses: a run naming release without --skip-tokens is
// refused before any request, live or dry run, since the release bot's token belongs to
// another account and this program mints none for it.
func TestRunReleaseWithoutSkipTokensRefuses(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"live run": {"--role", "release", "--repo", protectionRepo},
		"dry run":  {"--role", "release", "--repo", protectionRepo, "--dry-run"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := forgejotest.New()
			f.AddRepo(protectionRepo)
			files := newMemFiles()

			res := runProvisioning(t, f, files, nil, args...)
			if res.code != ExitFailure {
				t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitFailure, res.shown())
			}
			for _, want := range []string{"release", "--skip-tokens"} {
				if !strings.Contains(res.logs, want) {
					t.Errorf("logs = %q, want the refusal to name %s", res.shown(), want)
				}
			}
			if calls := f.CallLog(); len(calls) != 0 {
				t.Errorf("run sent %d requests, want none before the refusal", len(calls))
			}
			if got := tokenFileCount(files); got != 0 {
				t.Errorf("run wrote %d token files, want none", got)
			}
		})
	}
}

// TestRunRotateWithSkipTokensRefuses: --rotate asks for a new token and --skip-tokens
// asks for none, so the run refuses both together before any request, dry run or not;
// it never reports a plan that drops the rotation silently.
func TestRunRotateWithSkipTokensRefuses(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"live run": {"--rotate", "--skip-tokens"},
		"dry run":  {"--rotate", "--skip-tokens", "--dry-run"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := forgejotest.New()
			f.AddRepo(protectionRepo)
			for _, role := range []string{"polecat", "landing", "registry"} {
				user := DefaultBotPrefix + role
				f.SeedUser(user, user+"@"+DefaultBotEmailDomain)
			}
			files := newMemFiles()

			res := runProvisioning(t, f, files, nil, append([]string{"--repo", protectionRepo}, args...)...)
			if res.code != ExitFailure {
				t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitFailure, res.shown())
			}
			for _, want := range []string{"--rotate", "--skip-tokens"} {
				if !strings.Contains(res.logs, want) {
					t.Errorf("logs = %q, want the refusal to name %s", res.shown(), want)
				}
			}
			if calls := f.CallLog(); len(calls) != 0 {
				t.Errorf("run sent %d requests, want none before the refusal", len(calls))
			}
			if got := tokenFileCount(files); got != 0 {
				t.Errorf("run wrote %d token files, want none", got)
			}
		})
	}
}

// TestRevokeTokenRun: --revoke-token is a mode of its own. A run whose one --role bot
// holds the named token lists that bot's tokens, deletes exactly the named one and
// returns ok: it sends no request but the list and that DELETE, so it creates no user,
// mints no token, protects no repository and writes no token file.
func TestRevokeTokenRun(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	seedRevokeBot(t, f, revokeName, revokeOther)
	files := newMemFiles()

	res := runProvisioning(t, f, files, nil, "--role", "registry", "--revoke-token", revokeName)
	if res.code != ExitOK {
		t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitOK, res.shown())
	}
	want := []forgejotest.LoggedCall{
		{Method: http.MethodGet, Path: forgejotest.APIPath + "/admin/users/" + revokeBot + "/tokens"},
		{Method: http.MethodDelete, Path: forgejotest.APIPath + "/admin/users/" + revokeBot + "/tokens/" + revokeName},
	}
	calls := f.CallLog()
	if len(calls) != len(want) {
		t.Fatalf("run sent %d request(s) %v, want %v", len(calls), calls, want)
	}
	for i, w := range want {
		if calls[i].Method != w.Method || calls[i].Path != w.Path {
			t.Errorf("request %d = %s %s, want %s %s", i+1, calls[i].Method, calls[i].Path, w.Method, w.Path)
		}
	}
	if _, ok := f.TokenScopes(revokeBot, revokeName); ok {
		t.Errorf("the '%s' token survived the run", revokeName)
	}
	if _, ok := f.TokenScopes(revokeBot, revokeOther); !ok {
		t.Errorf("the run removed '%s' as well as '%s'", revokeOther, revokeName)
	}
	if got := tokenFileCount(files); got != 0 {
		t.Errorf("the run wrote %d token file(s), want none", got)
	}
	named := false
	for _, line := range strings.Split(res.logs, "\n") {
		if strings.Contains(line, "revoked") && strings.Contains(line, revokeName) && strings.Contains(line, revokeBot) {
			named = true
		}
	}
	if !named {
		t.Fatalf("logs %q do not name the bot and the revoked token", res.shown())
	}
}

// TestRevokeTokenDryRun: with --dry-run the same revoke lists the bot's tokens, logs
// that it would revoke the named one, and sends no DELETE, so the token survives and
// no write of any kind is sent.
func TestRevokeTokenDryRun(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	seedRevokeBot(t, f, revokeName, revokeOther)
	files := newMemFiles()

	res := runProvisioning(t, f, files, nil, "--role", "registry", "--revoke-token", revokeName, "--dry-run")
	if res.code != ExitOK {
		t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitOK, res.shown())
	}
	if deletes := deleteCalls(f); len(deletes) != 0 {
		t.Fatalf("the dry run sent %d DELETE(s): %v", len(deletes), deletes)
	}
	if writes := f.Writes(); len(writes) != 0 {
		t.Errorf("the dry run sent writes %v, want none", writes)
	}
	planned := false
	for _, line := range strings.Split(res.logs, "\n") {
		if strings.Contains(line, "would revoke") && strings.Contains(line, revokeName) {
			planned = true
		}
	}
	if !planned {
		t.Fatalf("logs %q do not say it would revoke '%s'", res.shown(), revokeName)
	}
	if _, ok := f.TokenScopes(revokeBot, revokeName); !ok {
		t.Errorf("the dry run removed the '%s' token", revokeName)
	}
	if got := tokenFileCount(files); got != 0 {
		t.Errorf("the dry run wrote %d token file(s), want none", got)
	}
}

// TestRevokeTokenRunRefuses drives a revoke the bot cannot satisfy through the run: each
// fails with the bot or the token named in the logs and sends no DELETE, so a revoke
// never falls through to the provision that would create a missing bot and mint it a
// token.
func TestRevokeTokenRunRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		seeded bool
		tokens []string
		revoke string
		want   string
	}{
		{
			name:   "the bot holds no such token",
			seeded: true,
			tokens: []string{revokeName, revokeOther},
			revoke: "absent",
			want:   "absent",
		},
		{
			name:   "the bot's only token",
			seeded: true,
			tokens: []string{revokeName},
			revoke: revokeName,
			want:   "leave the bot with no token",
		},
		{
			name:   "no such bot",
			revoke: revokeName,
			want:   revokeBot,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := forgejotest.New()
			if tc.seeded {
				seedRevokeBot(t, f, tc.tokens...)
			}
			files := newMemFiles()

			res := runProvisioning(t, f, files, nil, "--role", "registry", "--revoke-token", tc.revoke)
			if res.code != ExitFailure {
				t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitFailure, res.shown())
			}
			if !strings.Contains(res.logs, tc.want) {
				t.Errorf("logs = %q, want the failure to name %q", res.shown(), tc.want)
			}
			if deletes := deleteCalls(f); len(deletes) != 0 {
				t.Errorf("a refused revoke sent %d DELETE(s): %v", len(deletes), deletes)
			}
			if writes := f.Writes(); len(writes) != 0 {
				t.Errorf("a refused revoke sent writes %v, want none", writes)
			}
			if _, ok := f.UserEmail(revokeBot); ok && !tc.seeded {
				t.Errorf("the run created %s, want the refusal before any create", revokeBot)
			}
			if got := tokenFileCount(files); got != 0 {
				t.Errorf("a refused revoke wrote %d token file(s), want none", got)
			}
		})
	}
}

// TestProvisionNeedsOneRoleToRevoke: Run is exported and takes Options a caller can build
// without Parse, so a revoke with no single role is refused before any request rather
// than indexed into a bot the caller never named.
func TestProvisionNeedsOneRoleToRevoke(t *testing.T) {
	t.Parallel()
	for name, roles := range map[string][]string{
		"no role":   nil,
		"two roles": {"polecat", "registry"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := forgejotest.New()
			var logs []string
			p := revokeProvisioner(f, &logs)
			p.BotPrefix = DefaultBotPrefix

			err := provision(p, &Options{BotPrefix: DefaultBotPrefix, RevokeToken: revokeName, Roles: roles})
			if err == nil {
				t.Fatal("provision accepted a revoke with no single role, want a refusal")
			}
			if !strings.Contains(err.Error(), "--role") {
				t.Errorf("error %q does not name --role", err)
			}
			if calls := f.CallLog(); len(calls) != 0 {
				t.Errorf("the refusal sent %d request(s): %v", len(calls), calls)
			}
		})
	}
}

// TestRunSkipTokensDryRunPlanNamesTheSkippedStep: a dry run with --skip-tokens
// prints the token step as skipped and still plans the repository writes.
func TestRunSkipTokensDryRunPlanNamesTheSkippedStep(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	for _, role := range []string{"polecat", "landing", "registry"} {
		user := DefaultBotPrefix + role
		f.SeedUser(user, user+"@"+DefaultBotEmailDomain)
	}
	files := newMemFiles()

	res := runProvisioning(t, f, files, nil, "--repo", protectionRepo, "--dry-run", "--skip-tokens")
	if res.code != ExitOK {
		t.Fatalf("dry run = %d, want %d (logs: %s)", res.code, ExitOK, res.shown())
	}
	if !strings.Contains(res.logs, "tokens: skipped (--skip-tokens)") {
		t.Errorf("dry run logs = %q, want the skipped token step named", res.shown())
	}
	for _, want := range []string{
		"would grant bot-polecat write access to acme/rig",
		"would create branch protection main on acme/rig",
	} {
		if !strings.Contains(res.logs, want) {
			t.Errorf("dry run logs = %q, want %q", res.shown(), want)
		}
	}
	if writes := f.Writes(); len(writes) != 0 {
		t.Errorf("dry run sent writes %v, want none", writes)
	}
	if got := tokenFileCount(files); got != 0 {
		t.Errorf("dry run wrote %d token files, want none", got)
	}
}

// TestRunExitCodes: a run that fails at a step exits 1 and names the step's failure.
func TestRunExitCodes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		setup   func(f *forgejotest.Fake)
		env     map[string]string
		args    []string
		wantLog string
	}{
		{
			name:    "a 403 on the mint",
			setup:   func(f *forgejotest.Fake) { f.Adminless = true },
			args:    []string{"--repo", protectionRepo},
			wantLog: "site-administrator",
		},
		{
			name:    "a dropped whitelist entry",
			setup:   func(f *forgejotest.Fake) { f.DropWhitelistEntry = true },
			args:    []string{"--role", "registry", "--repo", protectionRepo},
			wantLog: "the write for main on acme/rig did not take",
		},
		{
			name:    "a repo the instance does not hold",
			args:    []string{"--repo", "acme/missing"},
			wantLog: "/repos/acme/missing/branch_protections returned 404",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := forgejotest.New()
			f.AddRepo(protectionRepo)
			if tc.setup != nil {
				tc.setup(f)
			}
			res := runProvisioning(t, f, newMemFiles(), tc.env, tc.args...)
			if res.code != ExitFailure {
				t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitFailure, res.shown())
			}
			if !strings.Contains(res.logs, tc.wantLog) {
				t.Errorf("logs = %q, want %q", res.shown(), tc.wantLog)
			}
		})
	}
}

// TestParseRefusesUsageWithItsMessage: a refused command line never reaches Run, so this
// is a Parse test and holds only the refusal and its message: Parse returns a
// *UsageError whose message names the value that failed. The exit code 2 is the
// command's, and cmd/forgejo-provision's TestMainUsageExitsTwo holds it for the same
// command lines.
func TestParseRefusesUsageWithItsMessage(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		args        []string
		wantMessage string
	}{
		"unknown option":            {args: []string{"--nope"}, wantMessage: "unknown option: --nope"},
		"unknown role":              {args: []string{"--role", "admin"}, wantMessage: "unknown role 'admin'"},
		"--repo without OWNER/NAME": {args: []string{"--repo", "gastown"}, wantMessage: "--repo 'gastown' must be OWNER/NAME"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Parse(tc.args, func(string) string { return "" })
			var refused *UsageError
			if !errors.As(err, &refused) {
				t.Fatalf("Parse(%v) = %v, want a usage refusal", tc.args, err)
			}
			if !strings.Contains(refused.Message, tc.wantMessage) {
				t.Errorf("Parse(%v) message = %q, want it to hold %q", tc.args, refused.Message, tc.wantMessage)
			}
		})
	}
}

// TestRunDeniedMintWritesNoTokenFile: a token the server refuses leaves no token file
// behind, so a later run is not fooled into thinking a token exists.
func TestRunDeniedMintWritesNoTokenFile(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.Adminless = true
	f.AddRepo(protectionRepo)
	files := newMemFiles()
	if res := runProvisioning(t, f, files, nil, "--repo", protectionRepo); res.code != ExitFailure {
		t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitFailure, res.shown())
	}
	if got := tokenFileCount(files); got != 0 {
		t.Errorf("refused mint wrote %d files, want none", got)
	}
}

// TestRunUnprotectedRepoProvisions: a repository with no protection yet gets only the
// main rule, created.
func TestRunUnprotectedRepoProvisions(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)

	res := runProvisioning(t, f, newMemFiles(), nil, "--repo", protectionRepo)
	if res.code != ExitOK {
		t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitOK, res.shown())
	}
	writes := f.Writes()
	if got := countCalls(writes, http.MethodPost, "/branch_protections"); got != 1 {
		t.Errorf("POSTs of a branch protection = %d, want 1 (main only)", got)
	}
	if got := countCalls(writes, http.MethodDelete, "/branch_protections"); got != 0 {
		t.Errorf("DELETEs of a branch protection = %d, want 0", got)
	}
}

// TestProvisionOrderClosedFirst: a run that fails at the first collaborator grant leaves the
// closed main rule on the repository and no grant, so a partial provision never leaves main
// open.
func TestProvisionOrderClosedFirst(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	res := runProvisioning(t, failingRoute{next: f, match: "/collaborators/", status: http.StatusInternalServerError}, newMemFiles(), nil, "--repo", protectionRepo)
	if res.code != ExitFailure {
		t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitFailure, res.shown())
	}
	for _, role := range []string{"polecat", "landing", "registry", "viewer"} {
		if got := f.Permission(protectionRepo, DefaultBotPrefix+role); got != "" {
			t.Errorf("%s holds %q, want no grant: the run failed at the first one", DefaultBotPrefix+role, got)
		}
	}
	rule := f.Rule(protectionRepo, fixtureMainRule)
	if rule == nil {
		t.Fatalf("main rule absent after a failure at the first grant, want the closed rule in place")
	}
	merged := baseEnv()
	opts, err := Parse([]string{"--repo", protectionRepo}, func(name string) string { return merged[name] })
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !carries(rule, ClosedMainRule(*opts)) {
		t.Errorf("main rule = %v, want the closed form %v", rule, ClosedMainRule(*opts))
	}
	if carries(rule, MainRule(*opts)) {
		t.Errorf("main rule = %v, want the closed form: the landing bot cannot be named before its grant", rule)
	}
}

// TestProvisionOrderFinalPatch: a clean run ends with the final main rule, which patches the
// landing bot onto the merge whitelist once the grants have made it a collaborator, and with
// every role's grant in place (gt-fn9e6.23).
func TestProvisionOrderFinalPatch(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	if res := runProvisioning(t, f, newMemFiles(), nil, "--repo", protectionRepo); res.code != ExitOK {
		t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitOK, res.shown())
	}
	merged := baseEnv()
	opts, err := Parse([]string{"--repo", protectionRepo}, func(name string) string { return merged[name] })
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	rule := f.Rule(protectionRepo, fixtureMainRule)
	if rule == nil {
		t.Fatalf("main rule absent after a clean run, want the final rule")
	}
	if !carries(rule, MainRule(*opts)) {
		t.Errorf("main rule = %v, want the final form %v", rule, MainRule(*opts))
	}
	for _, want := range []struct{ role, perm string }{
		{"polecat", permissionWrite},
		{"landing", permissionWrite},
		{"registry", ""},
	} {
		if got := f.Permission(protectionRepo, DefaultBotPrefix+want.role); got != want.perm {
			t.Errorf("%s holds %q, want %q", DefaultBotPrefix+want.role, got, want.perm)
		}
	}
}

// TestProvisionOrderFinalPatchFails: a run that fails at the final rule patch leaves the
// repository on the closed rule with every grant already made, so a provision that stops
// part way never leaves main open; a repeat converges to the final rule, and a repeat of
// that clean state sends no write (gt-fn9e6.23).
func TestProvisionOrderFinalPatchFails(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	files := newMemFiles()

	// The final patch is the PATCH of the main rule; every earlier write succeeds.
	failed := runProvisioning(t, failingRoute{next: f, match: "/branch_protections/" + fixtureMainRule, status: http.StatusInternalServerError}, files, nil, "--repo", protectionRepo)
	if failed.code != ExitFailure {
		t.Fatalf("run = %d, want %d (logs: %s)", failed.code, ExitFailure, failed.shown())
	}
	if !strings.Contains(failed.logs, "PATCH /repos/"+protectionRepo+"/branch_protections/"+fixtureMainRule+": unexpected HTTP 500") {
		t.Errorf("logs = %q, want the failed final patch named", failed.shown())
	}
	merged := baseEnv()
	opts, err := Parse([]string{"--repo", protectionRepo}, func(name string) string { return merged[name] })
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	rule := f.Rule(protectionRepo, fixtureMainRule)
	if rule == nil {
		t.Fatalf("main rule absent after a failed final patch, want the closed rule in place")
	}
	if !carries(rule, ClosedMainRule(*opts)) {
		t.Errorf("main rule = %v, want the closed form %v", rule, ClosedMainRule(*opts))
	}
	if carries(rule, MainRule(*opts)) {
		t.Errorf("main rule = %v, want the closed form: the final patch did not take", rule)
	}
	for _, want := range []struct{ role, perm string }{
		{"polecat", permissionWrite},
		{"landing", permissionWrite},
		{"registry", ""},
	} {
		if got := f.Permission(protectionRepo, DefaultBotPrefix+want.role); got != want.perm {
			t.Errorf("%s holds %q, want %q: the grants come before the final patch", DefaultBotPrefix+want.role, got, want.perm)
		}
	}

	// A repeat over that state patches the closed rule into the final one.
	before := len(f.CallLog())
	repeat := runProvisioning(t, f, files, nil, "--repo", protectionRepo)
	if repeat.code != ExitOK {
		t.Fatalf("repeat run = %d, want %d (logs: %s)", repeat.code, ExitOK, repeat.shown())
	}
	if got := countCalls(f.CallLog()[before:], http.MethodPatch, "/branch_protections/"+fixtureMainRule); got != 1 {
		t.Errorf("PATCHes of the main rule on the repeat = %d, want 1", got)
	}
	if rule = f.Rule(protectionRepo, fixtureMainRule); rule == nil || !carries(rule, MainRule(*opts)) {
		t.Errorf("main rule after the repeat = %v, want the final form %v", rule, MainRule(*opts))
	}

	// A repeat of the clean state sends no write.
	before = len(f.CallLog())
	again := runProvisioning(t, f, files, nil, "--repo", protectionRepo)
	if again.code != ExitOK {
		t.Fatalf("second repeat = %d, want %d (logs: %s)", again.code, ExitOK, again.shown())
	}
	if writes := nonGET(f.CallLog()[before:]); len(writes) != 0 {
		t.Errorf("second repeat sent writes %v, want none", writes)
	}
}

// TestProvisionOrderBetweenGrants: a run that fails at the second grant leaves the closed main
// rule and only the grant already made, so a provision that stops between the grants never
// leaves main open; a repeat converges to the final rule with every grant, and a repeat of
// that clean state sends no write (gt-fn9e6.23).
func TestProvisionOrderBetweenGrants(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	files := newMemFiles()

	// The default role order grants the polecat first and the landing bot second. Only the
	// landing bot's write fails; its read still answers 404, so the run stops after the first
	// grant rather than at the second one's read.
	failed := runProvisioning(t, failingRoute{
		next:   f,
		match:  "/collaborators/" + fixtureLandingBot,
		method: http.MethodPut,
		status: http.StatusInternalServerError,
	}, files, nil, "--repo", protectionRepo)
	if failed.code != ExitFailure {
		t.Fatalf("run = %d, want %d (logs: %s)", failed.code, ExitFailure, failed.shown())
	}
	if !strings.Contains(failed.logs, "PUT /repos/"+protectionRepo+"/collaborators/"+fixtureLandingBot+": unexpected HTTP 500") {
		t.Errorf("logs = %q, want the failed second grant named", failed.shown())
	}
	merged := baseEnv()
	opts, err := Parse([]string{"--repo", protectionRepo}, func(name string) string { return merged[name] })
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	rule := f.Rule(protectionRepo, fixtureMainRule)
	if rule == nil {
		t.Fatalf("main rule absent after a failure between the grants, want the closed rule in place")
	}
	if !carries(rule, ClosedMainRule(*opts)) {
		t.Errorf("main rule = %v, want the closed form %v", rule, ClosedMainRule(*opts))
	}
	for _, want := range []struct{ role, perm string }{
		{"polecat", permissionWrite},
		{"landing", ""},
		{"registry", ""},
	} {
		if got := f.Permission(protectionRepo, DefaultBotPrefix+want.role); got != want.perm {
			t.Errorf("%s holds %q, want %q: the run stopped at the second grant", DefaultBotPrefix+want.role, got, want.perm)
		}
	}
	// A repeat over that state patches the closed rule into the final one and makes the
	// remaining grants.
	before := len(f.CallLog())
	repeat := runProvisioning(t, f, files, nil, "--repo", protectionRepo)
	if repeat.code != ExitOK {
		t.Fatalf("repeat run = %d, want %d (logs: %s)", repeat.code, ExitOK, repeat.shown())
	}
	if got := countCalls(f.CallLog()[before:], http.MethodPatch, "/branch_protections/"+fixtureMainRule); got != 1 {
		t.Errorf("PATCHes of the main rule on the repeat = %d, want 1", got)
	}
	if rule = f.Rule(protectionRepo, fixtureMainRule); rule == nil || !carries(rule, MainRule(*opts)) {
		t.Errorf("main rule after the repeat = %v, want the final form %v", rule, MainRule(*opts))
	}
	for _, want := range []struct{ role, perm string }{
		{"polecat", permissionWrite},
		{"landing", permissionWrite},
	} {
		if got := f.Permission(protectionRepo, DefaultBotPrefix+want.role); got != want.perm {
			t.Errorf("after the repeat %s holds %q, want %q", DefaultBotPrefix+want.role, got, want.perm)
		}
	}

	// A repeat of the clean state sends no write.
	before = len(f.CallLog())
	again := runProvisioning(t, f, files, nil, "--repo", protectionRepo)
	if again.code != ExitOK {
		t.Fatalf("second repeat = %d, want %d (logs: %s)", again.code, ExitOK, again.shown())
	}
	if writes := nonGET(f.CallLog()[before:]); len(writes) != 0 {
		t.Errorf("second repeat sent writes %v, want none", writes)
	}
}

// TestRunProtectsBeforeAccess: the closed main rule is written before the first collaborator
// grant, and the final rule, which names the landing bot, only after the grant that makes it
// a collaborator, which Forgejo requires (gt-fn9e6.23).
func TestRunProtectsBeforeAccess(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	if res := runProvisioning(t, f, newMemFiles(), nil, "--repo", protectionRepo); res.code != ExitOK {
		t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitOK, res.shown())
	}
	closed, grant, final := -1, -1, -1
	for i, c := range f.Writes() {
		switch {
		case c.Method == http.MethodPost && strings.Contains(c.Path, "/branch_protections") && closed < 0:
			closed = i
		case c.Method == http.MethodPut && strings.Contains(c.Path, "/collaborators/") && grant < 0:
			grant = i
		case c.Method == http.MethodPatch && strings.Contains(c.Path, "/branch_protections/main") && final < 0:
			final = i
		}
	}
	if closed < 0 || grant < 0 || final < 0 || !(closed < grant && grant < final) {
		t.Errorf("closed rule write at %d, first grant at %d, final rule write at %d: want the closed rule first, the grants, then the final rule", closed, grant, final)
	}
}

// TestRunViewerRoleReadsOnly: provisioning the viewer role grants it read on the repository
// and gives no write to the polecat bot that the run does not name.
func TestRunViewerRoleReadsOnly(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	// The landing bot already holds write access, or the protection's whitelist entry is
	// dropped and the run fails (gt-fn9e6.23).
	if status, _ := f.Call(t, http.MethodPut, "/repos/"+protectionRepo+"/collaborators/"+fixtureLandingBot, forgejotest.JSONBody(map[string]string{"permission": permissionWrite})); status != http.StatusNoContent {
		t.Fatalf("grant %s write: status %d, want 204", fixtureLandingBot, status)
	}

	res := runProvisioning(t, f, newMemFiles(), nil, "--role", "viewer", "--repo", protectionRepo)
	if res.code != ExitOK {
		t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitOK, res.shown())
	}
	if got := f.Permission(protectionRepo, "bot-viewer"); got != permissionRead {
		t.Errorf("viewer permission = %q, want %q", got, permissionRead)
	}
	if got := f.Permission(protectionRepo, "bot-polecat"); got != "" {
		t.Errorf("polecat permission = %q, want none: the viewer run names no polecat", got)
	}
	if got := f.Token("bot-viewer", DefaultTokenName); got == "" {
		t.Errorf("viewer holds no token, want one minted for the viewer role")
	}
}

// TestRunFailsWhenAUserReadFails: a bot account read that answers neither found nor missing
// stops the run at that role, before any token is minted or any repository is touched.
func TestRunFailsWhenAUserReadFails(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	files := newMemFiles()

	res := runProvisioning(t, failingRoute{next: f, match: "/users/bot-polecat", status: http.StatusInternalServerError}, files, nil, "--repo", protectionRepo)
	if res.code != ExitFailure {
		t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitFailure, res.shown())
	}
	if !strings.Contains(res.logs, "GET /users/bot-polecat: unexpected HTTP 500") {
		t.Errorf("logs = %q, want the failed read named", res.shown())
	}
	if got := tokenFileCount(files); got != 0 {
		t.Errorf("failed read wrote %d token files, want none", got)
	}
	if writes := f.Writes(); len(writes) != 0 {
		t.Errorf("failed read sent writes %v, want none", writes)
	}
}

// TestRunFailsWhenTheViewerReadFails: the viewer read is made only for a run that does not
// provision the viewer role, and a read it cannot judge fails the run rather than skipping
// the grant.
func TestRunFailsWhenTheViewerReadFails(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)

	res := runProvisioning(t, failingRoute{next: f, match: "/users/bot-viewer", status: http.StatusInternalServerError}, newMemFiles(), nil, "--repo", protectionRepo)
	if res.code != ExitFailure {
		t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitFailure, res.shown())
	}
	if !strings.Contains(res.logs, "GET /users/bot-viewer: unexpected HTTP 500") {
		t.Errorf("logs = %q, want the failed viewer read named", res.shown())
	}
	if got := f.Permission(protectionRepo, "bot-viewer"); got != "" {
		t.Errorf("viewer permission = %q, want none: the grant was never reached", got)
	}
}

// TestRunProvisionRepoRejectsAnUnknownRole: provisionRepo is the step that asks each role's
// repository access, so a role it has no access for is refused before any request. A
// command line never gets this far, since Parse refuses an unknown role first.
func TestRunProvisionRepoRejectsAnUnknownRole(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	p := &Provisioner{
		Client:    &Client{API: forgejotest.APIRoot + forgejotest.APIPath, HTTP: &http.Client{Transport: f}, Token: newSecret(fixtureToken)},
		BotPrefix: DefaultBotPrefix,
	}

	err := provisionRepo(p, protectionRepo, &Options{Roles: []string{"widget"}})
	if err == nil || !strings.Contains(err.Error(), "widget") {
		t.Fatalf("provisionRepo = %v, want the unknown role named", err)
	}
	if calls := f.CallLog(); len(calls) != 0 {
		t.Errorf("requests sent for an unknown role: %v", calls)
	}
}

// TestRunNeverPrintsATokenOrTouchesTheRealHome: over every scenario, the output holds
// neither the admin token, the decoy nor any token minted; every file written lands under
// the config dir; and the HOME file is never read.
func TestRunNeverPrintsATokenOrTouchesTheRealHome(t *testing.T) {
	t.Parallel()
	scenarios := []struct {
		name  string
		setup func(t *testing.T, f *forgejotest.Fake)
		env   map[string]string
		prime []string
		args  []string
	}{
		{
			name: "a fresh provision",
			setup: func(t *testing.T, f *forgejotest.Fake) {
				f.AddRepo(protectionRepo)
			},
			args: []string{"--repo", protectionRepo},
		},
		{
			name: "a drifted rule",
			setup: func(t *testing.T, f *forgejotest.Fake) {
				f.AddRepo(protectionRepo)
				holdDriftedMain(t, f)
			},
			args: []string{"--repo", protectionRepo},
		},
		{
			name: "a rotation",
			setup: func(t *testing.T, f *forgejotest.Fake) {
				f.AddRepo(protectionRepo)
			},
			prime: []string{"--repo", protectionRepo},
			args:  []string{"--repo", protectionRepo, "--rotate"},
		},
		{
			name: "the broker's token",
			setup: func(t *testing.T, f *forgejotest.Fake) {
				f.AddRepo(protectionRepo)
			},
			env:  map[string]string{"GT_AUTH_FORGEJO_TOKEN": fixtureToken, "FORGEJO_ADMIN_ENV": ""},
			args: []string{"--repo", protectionRepo},
		},
		{
			name: "a dry run",
			setup: func(t *testing.T, f *forgejotest.Fake) {
				f.AddRepo(protectionRepo)
			},
			args: []string{"--repo", protectionRepo, "--dry-run"},
		},
		{
			name: "a refused mint",
			setup: func(t *testing.T, f *forgejotest.Fake) {
				f.Adminless = true
				f.AddRepo(protectionRepo)
			},
			args: []string{"--repo", protectionRepo},
		},
		{
			name: "a dropped whitelist entry",
			setup: func(t *testing.T, f *forgejotest.Fake) {
				f.DropWhitelistEntry = true
				f.AddRepo(protectionRepo)
			},
			args: []string{"--role", "registry", "--repo", protectionRepo},
		},
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			f := forgejotest.New()
			sc.setup(t, f)
			files := newMemFiles()
			var logs string
			if sc.prime != nil {
				logs += runProvisioning(t, f, files, sc.env, sc.prime...).logs
			}
			res := runProvisioning(t, f, files, sc.env, sc.args...)
			logs += res.logs

			secrets := []namedSecret{{"admin token", fixtureToken}, {"decoy token", decoyToken}}
			for i, minted := range mintedValues(f) {
				secrets = append(secrets, namedSecret{fmt.Sprintf("minted token %d", i+1), minted})
			}
			if msg := leakReport(logs, secrets); msg != "" {
				t.Error(msg)
			}
			for path := range files.files {
				// The hook list is the one file outside the config dir a run may write.
				if path == DefaultWorkflowList {
					continue
				}
				if !strings.HasPrefix(path, fixtureConfigDir+"/") {
					t.Errorf("wrote %s, outside the config dir %s", path, fixtureConfigDir)
				}
			}
			for _, path := range res.reads {
				if path != fixtureAdminFile {
					t.Errorf("read %s, want only the admin token file", path)
				}
			}
		})
	}
}

// TestRunLeakReportNeverQuotesOutput: the failure message of the no-token check names
// the secret it found and where, and never quotes the output that holds it. A failing
// assertion has to be safe to paste into a bead.
func TestRunLeakReportNeverQuotesOutput(t *testing.T) {
	t.Parallel()
	secret := namedSecret{name: "minted token 1", value: "0123456789abcdef0123456789abcdef01234567"}
	output := "forgejo-provision: prefix " + secret.value + " suffix"
	msg := leakReport(output, []namedSecret{secret})
	if msg == "" {
		t.Fatalf("leakReport(output holding the secret) = \"\", want the leak named")
	}
	if strings.Contains(msg, secret.value) {
		t.Errorf("leakReport message %q quotes the secret", msg)
	}
	if strings.Contains(msg, output) {
		t.Errorf("leakReport message %q quotes the output", msg)
	}
	if !strings.Contains(msg, secret.name) {
		t.Errorf("leakReport message %q does not name %q", msg, secret.name)
	}
	if clean := leakReport("forgejo-provision: provisioning complete", []namedSecret{secret}); clean != "" {
		t.Errorf("leakReport(clean output) = %q, want none", clean)
	}
}

// TestRunCancelledBeforeStartSendsNothing: a run whose context is already cancelled
// fails at its first request and sends none: the fake records no call.
func TestRunCancelledBeforeStartSendsNothing(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := runProvisioningCtx(ctx, t, &ctxRoute{next: f}, newMemFiles(), nil, "--repo", protectionRepo)
	if res.code != ExitFailure {
		t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitFailure, res.shown())
	}
	if !strings.Contains(res.logs, "request failed") {
		t.Errorf("logs = %q, want the cancelled request failed", res.shown())
	}
	if calls := f.CallLog(); len(calls) != 0 {
		t.Errorf("requests reached the server under a cancelled context: %v", calls)
	}
}

// TestRunCancelledBetweenTwoRequestsSendsNoMore: the context is cancelled while the
// second request is handled; that request is served, the run fails at the third, and
// the server records exactly two requests.
func TestRunCancelledBetweenTwoRequestsSendsNoMore(t *testing.T) {
	t.Parallel()
	f := forgejotest.New()
	f.AddRepo(protectionRepo)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res := runProvisioningCtx(ctx, t, &ctxRoute{next: f, cancelAfter: 2, cancel: cancel}, newMemFiles(), nil, "--repo", protectionRepo)
	if res.code != ExitFailure {
		t.Fatalf("run = %d, want %d (logs: %s)", res.code, ExitFailure, res.shown())
	}
	if !strings.Contains(res.logs, "request failed") {
		t.Errorf("logs = %q, want the request after the cancel failed", res.shown())
	}
	if calls := f.CallLog(); len(calls) != 2 {
		t.Errorf("the server recorded %d requests, want 2: the request after the cancel must not be sent", len(calls))
	}
}

// TestRunResultShownNeverQuotesASecret: the logs a failure message quotes have every known
// secret value replaced by its name, so a failing assertion can be pasted into a bead.
func TestRunResultShownNeverQuotesASecret(t *testing.T) {
	t.Parallel()
	r := runResult{logs: "a " + fixtureToken + " b " + decoyToken + " c " + mintedSecret + " d"}
	shown := r.shown()
	for _, secret := range []string{fixtureToken, decoyToken, mintedSecret} {
		if strings.Contains(shown, secret) {
			t.Errorf("shown() still holds a secret value (%d bytes) in %d bytes of output", len(secret), len(shown))
		}
	}
	for _, name := range []string{"<admin token>", "<decoy token>", "<minted token>"} {
		if !strings.Contains(shown, name) {
			t.Errorf("shown() does not name %s", name)
		}
	}
}
