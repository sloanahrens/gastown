package openshellprov

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// fakeRunner records each call and answers it through reply when reply is set,
// and with the scripted result otherwise, so no process starts.
type fakeRunner struct {
	calls  []string
	stdout []byte
	stderr []byte
	err    error
	reply  func(cmd string) ([]byte, []byte, error)
}

func (f *fakeRunner) Run(name string, args []string, _ []string, _ io.Reader) ([]byte, []byte, error) {
	cmd := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, cmd)
	if f.reply != nil {
		return f.reply(cmd)
	}
	return f.stdout, f.stderr, f.err
}

// pagedRunner answers provider list with only the page asked for, 100 if none.
type pagedRunner struct {
	providers []string
	calls     []string
}

func (p *pagedRunner) Run(name string, args []string, _ []string, _ io.Reader) ([]byte, []byte, error) {
	p.calls = append(p.calls, strings.Join(append([]string{name}, args...), " "))
	page := 100
	if i := slices.Index(args, "--page-size"); i >= 0 && i+1 < len(args) {
		if size, err := strconv.Atoi(args[i+1]); err == nil {
			page = size
		}
	}
	return []byte("NAME TYPE\n" + strings.Join(p.providers[:min(page, len(p.providers))], "\n") + "\n"), nil, nil
}

// An empty command has no program to start, so Run fails before any process
// exists; the runner's failure return is reached without spawning anything.
func TestExecRunnerReturnsAStartFailure(t *testing.T) {
	t.Parallel()
	runner := ExecRunner{Command: func(string, ...string) *exec.Cmd { return &exec.Cmd{} }}
	stdout, stderr, err := runner.Run("openshell", []string{"provider", "list"}, nil, nil)
	if err == nil {
		t.Fatal("Run of an unstartable command = nil error, want the start failure")
	}
	if len(stdout) != 0 || len(stderr) != 0 {
		t.Errorf("output = %q / %q after a start failure, want none", stdout, stderr)
	}
}

// failingWriter refuses every write, so the export's copy-out error is reached.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestClientPutsTheGatewayFlagBeforeTheSubcommand(t *testing.T) {
	t.Parallel()
	calls := []struct {
		name string
		run  func(c Client) error
		subs []string
	}{
		{"ProviderExists", func(c Client) error { _, err := c.ProviderExists("deepseek"); return err }, []string{"provider list --page-size 1000"}},
		{"ProfileExists", func(c Client) error { _, err := c.ProfileExists("forgejo-polecat"); return err }, []string{"profile list --global", "profile list"}},
		{"ExportProfile", func(c Client) error { return c.ExportProfile("forgejo-polecat", io.Discard) }, []string{"profile export --global -- forgejo-polecat"}},
	}
	for _, tc := range calls {
		t.Run(tc.name+" with a gateway", func(t *testing.T) {
			t.Parallel()
			fake := &fakeRunner{}
			if err := tc.run(Client{Run: fake, Gateway: "k8s"}); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			want := make([]string, len(tc.subs))
			for i, sub := range tc.subs {
				want[i] = "openshell -g k8s " + sub
			}
			if !slices.Equal(fake.calls, want) {
				t.Errorf("calls = %q, want %q", fake.calls, want)
			}
		})
		t.Run(tc.name+" without a gateway", func(t *testing.T) {
			t.Parallel()
			fake := &fakeRunner{}
			if err := tc.run(Client{Run: fake}); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			want := make([]string, len(tc.subs))
			for i, sub := range tc.subs {
				want[i] = "openshell " + sub
			}
			if !slices.Equal(fake.calls, want) {
				t.Errorf("calls = %q, want %q", fake.calls, want)
			}
		})
	}
}

func TestProviderExistsFirstColumnOnly(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		listing string
		want    bool
	}{
		{name: "the name in the first column", listing: "NAME TYPE\ndeepseek deepseek-claude\n", want: true},
		{name: "a longer name that starts with it", listing: "NAME TYPE\ndeepseek-legacy deepseek-claude\n", want: false},
		{name: "the name in a later column", listing: "NAME TYPE\nother deepseek\n", want: false},
		{name: "a substring of the name", listing: "NAME TYPE\nxdeepseek deepseek-claude\n", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeRunner{stdout: []byte(tc.listing)}
			got, err := (Client{Run: fake}).ProviderExists("deepseek")
			if err != nil {
				t.Fatalf("ProviderExists(deepseek) over %q: %v", tc.listing, err)
			}
			if got != tc.want {
				t.Errorf("ProviderExists(deepseek) over %q = %v, want %v", tc.listing, got, tc.want)
			}
		})
	}
}

// A failed provider list is an error even when its partial output names the
// provider. It must never read as absent, and it must never read as present.
func TestProviderListFailureIsAnError(t *testing.T) {
	t.Parallel()
	fake := &fakeRunner{stdout: []byte("deepseek deepseek-claude\n"), err: errors.New("gateway down")}
	exists, err := (Client{Run: fake}).ProviderExists("deepseek")
	if err == nil {
		t.Fatalf("ProviderExists(deepseek) after a failed list = (%v, nil), want an error", exists)
	}
	if want := "openshell provider list failed, so whether provider deepseek exists is unknown"; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want it to contain %q", err, want)
	}
	if exists {
		t.Error("ProviderExists after a failed list reported the provider as present")
	}
}

// TestReadsSeeAProviderBeyondTheFirstPage is the bug: the gateway returns 100
// providers by default. Both reads ask for the page size, so the 150th is seen.
func TestReadsSeeAProviderBeyondTheFirstPage(t *testing.T) {
	t.Parallel()
	providers := make([]string, 0, 150)
	for i := 1; i < 150; i++ {
		providers = append(providers, fmt.Sprintf("forgejo-seat-filler-%d", i))
	}
	providers = append(providers, seatProviderPrefix+"furiosa")
	exists, err := (Client{Run: &pagedRunner{providers: providers}}).ProviderExists(seatProviderPrefix + "furiosa")
	if err != nil || !exists {
		t.Fatalf("ProviderExists of the 150th provider = (%v, %v), want (true, nil)", exists, err)
	}
	missing, err := (Client{Run: &pagedRunner{providers: providers}}).MissingSeatProviders([]string{"furiosa"})
	if err != nil || len(missing) != 0 {
		t.Fatalf("MissingSeatProviders = (%q, %v), want no seat missing", missing, err)
	}
}

// TestReadsRefuseAFullPage refuses a listing that fills the page: openshell may
// have cut it short, so neither read answers from it.
func TestReadsRefuseAFullPage(t *testing.T) {
	t.Parallel()
	providers := make([]string, providerPageSize)
	for i := range providers {
		providers[i] = fmt.Sprintf("forgejo-seat-filler-%d", i)
	}
	exists, err := (Client{Run: &pagedRunner{providers: providers}}).ProviderExists("provider-1")
	if err == nil || exists || !strings.Contains(err.Error(), "may be truncated") {
		t.Errorf("ProviderExists over a full page = (%v, %v), want an error saying the listing may be truncated", exists, err)
	}
	missing, err := (Client{Run: &pagedRunner{providers: providers}}).MissingSeatProviders([]string{"furiosa"})
	if err == nil || missing != nil || !strings.Contains(err.Error(), "may be truncated") {
		t.Errorf("MissingSeatProviders over a full page = (%q, %v), want an error saying the listing may be truncated", missing, err)
	}
}

// A failed profile list is fatal and carries the captured output, so a clash
// later is not what the operator sees. It must never read as absent.
func TestProfileListFailureIsFatalWithOutput(t *testing.T) {
	t.Parallel()
	fake := &fakeRunner{stderr: []byte("gateway unreachable\n"), err: errors.New("exit 1")}
	exists, err := (Client{Run: fake}).ProfileExists("forgejo-polecat")
	if err == nil {
		t.Fatalf("ProfileExists after a failed list = (%v, nil), want an error", exists)
	}
	for _, want := range []string{
		"openshell profile list --global failed, so whether profile forgejo-polecat exists is unknown:",
		"gateway unreachable",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to contain %q", err, want)
		}
	}
	if exists {
		t.Error("ProfileExists after a failed list reported the profile as present")
	}
}

func TestProfileExistsReadsTheListing(t *testing.T) {
	t.Parallel()
	fake := &fakeRunner{stdout: []byte("NAME SCOPE\nforgejo-polecat global\n")}
	exists, err := (Client{Run: fake}).ProfileExists("forgejo-polecat")
	if err != nil || !exists {
		t.Fatalf("ProfileExists(forgejo-polecat) = (%v, %v), want (true, nil)", exists, err)
	}
}

const (
	globalProfileList    = "openshell profile list --global"
	workspaceProfileList = "openshell profile list"
)

// TestProfileExistsReadsBothScopes is the bug: a profile the gateway holds in
// the workspace scope is not in the global listing, and answering false there
// lints and imports it into a clash.
func TestProfileExistsReadsBothScopes(t *testing.T) {
	t.Parallel()
	t.Run("a profile only the workspace list holds exists", func(t *testing.T) {
		t.Parallel()
		fake := &fakeRunner{reply: answerWith(
			answer{match: globalProfileList, out: "deepseek-claude global\n"},
			answer{match: workspaceProfileList, out: "anthropic-oauth workspace\n"},
		)}
		exists, err := (Client{Run: fake}).ProfileExists("anthropic-oauth")
		if err != nil || !exists {
			t.Fatalf("ProfileExists(anthropic-oauth) = (%v, %v), want (true, nil)", exists, err)
		}
		if want := []string{globalProfileList, workspaceProfileList}; !slices.Equal(fake.calls, want) {
			t.Errorf("calls = %q, want %q", fake.calls, want)
		}
	})
	t.Run("a profile neither list holds is absent", func(t *testing.T) {
		t.Parallel()
		exists, err := (Client{Run: &fakeRunner{}}).ProfileExists("anthropic-oauth")
		if err != nil || exists {
			t.Fatalf("ProfileExists(anthropic-oauth) = (%v, %v), want (false, nil)", exists, err)
		}
	})
	t.Run("a failed workspace list is an error carrying its stderr", func(t *testing.T) {
		t.Parallel()
		fake := &fakeRunner{reply: answerWith(
			answer{match: globalProfileList},
			answer{match: workspaceProfileList, stderr: "workspace unreachable\n", err: errors.New("exit 1")},
		)}
		exists, err := (Client{Run: fake}).ProfileExists("anthropic-oauth")
		if err == nil || exists {
			t.Fatalf("ProfileExists after a failed workspace list = (%v, %v), want (false, an error)", exists, err)
		}
		for _, want := range []string{
			"openshell profile list failed, so whether profile anthropic-oauth exists is unknown:",
			"workspace unreachable",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q, want it to contain %q", err, want)
			}
		}
	})
}

// TestImportProfilesSkipsAProfileOnlyInTheWorkspaceScope is the run the bug
// broke: the gateway holds the profile in the workspace scope, so the run must
// report it exists instead of linting and importing it. forgejo-polecat is the
// row that used to be sent into the global export and stale check, which the
// gateway cannot answer for a workspace-scoped profile.
func TestImportProfilesSkipsAProfileOnlyInTheWorkspaceScope(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"anthropic-oauth", "forgejo-polecat"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			runner := &scriptRunner{reply: answerWith(
				answer{match: globalProfileList},
				answer{match: workspaceProfileList, out: id + " workspace\n"},
			)}
			files := newMemFiles(profileFile{id + ".yaml", "id: " + id + "\n"})
			run, out := newTestRun(runner, files)
			if err := run.ImportProfiles(); err != nil {
				t.Fatalf("ImportProfiles: %v", err)
			}
			if want := []string{globalProfileList, workspaceProfileList}; !slices.Equal(runner.calls, want) {
				t.Errorf("calls = %q, want the two listings and nothing else", runner.calls)
			}
			if want := "openshell-providers: profile " + id + " exists\n"; out.String() != want {
				t.Errorf("output = %q, want %q", out.String(), want)
			}
		})
	}
}

func TestExportProfileWritesStdoutAndFailsLoudly(t *testing.T) {
	t.Parallel()
	t.Run("success writes the profile to out", func(t *testing.T) {
		t.Parallel()
		fake := &fakeRunner{stdout: []byte("id: forgejo-polecat\n")}
		var out bytes.Buffer
		if err := (Client{Run: fake}).ExportProfile("forgejo-polecat", &out); err != nil {
			t.Fatalf("ExportProfile: %v", err)
		}
		if got := out.String(); got != "id: forgejo-polecat\n" {
			t.Errorf("out = %q, want the profile's stdout", got)
		}
	})
	t.Run("failure names the export and writes nothing", func(t *testing.T) {
		t.Parallel()
		fake := &fakeRunner{stdout: []byte("partial"), stderr: []byte("no such profile\n"), err: errors.New("exit 1")}
		var out bytes.Buffer
		err := (Client{Run: fake}).ExportProfile("forgejo-polecat", &out)
		if err == nil {
			t.Fatal("ExportProfile after a failed export = nil, want an error")
		}
		for _, want := range []string{
			"openshell profile export --global forgejo-polecat failed, so whether it binds the gateway's endpoint is unknown:",
			"no such profile",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q, want it to contain %q", err, want)
			}
		}
		if out.Len() != 0 {
			t.Errorf("out = %q after a failed export, want nothing written", out.String())
		}
	})
	t.Run("a refused write is an error", func(t *testing.T) {
		t.Parallel()
		fake := &fakeRunner{stdout: []byte("id: forgejo-polecat\n")}
		err := (Client{Run: fake}).ExportProfile("forgejo-polecat", failingWriter{})
		if err == nil || !strings.Contains(err.Error(), "disk full") {
			t.Fatalf("ExportProfile with a refused write = %v, want the write error", err)
		}
	})
}
