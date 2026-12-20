package cmd

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/bdgateway"
	"github.com/steveyegge/gastown/internal/constants"
)

const rigAddInitArgs = "init --prefix gt --database gastown --server --server-user daemon --force --skip-agents"

const rigAddLoginPassword = "login-fixture-secret"

const rigAddLoginArgs = " login BEADS_DOLT_SERVER_USER=daemon BEADS_DOLT_PASSWORD=" + rigAddLoginPassword

// rigAddTypeEvents is the runner events for the two bead type config sets.
func rigAddTypeEvents(dir string) []string {
	return []string{
		"bd.real in " + dir + ": config set types.custom " + constants.BeadsCustomTypes + rigAddLoginArgs,
		"bd.real in " + dir + ": config set types.infra " + constants.BeadsInfraTypes + rigAddLoginArgs,
	}
}

// fakeRigAddWorkspace returns a rigAddWorkspace whose seams record each call in
// order, so a test asserts what ran and in what order without a bd.real or a
// gateway. The temp directory is the test's own, so nothing touches the host.
func fakeRigAddWorkspace(t *testing.T, gatewayURL string) (rigAddWorkspace, *[]string, string) {
	t.Helper()
	dir := t.TempDir()
	var events []string
	return rigAddWorkspace{
		gatewayURL: gatewayURL,
		push: func(_ context.Context, townRoot string) (string, error) {
			events = append(events, "push "+townRoot)
			return "manifest-sha", nil
		},
		bdReal: func(_ context.Context, workDir string, argv, login []string) error {
			events = append(events, "bd.real in "+workDir+": "+strings.Join(argv, " ")+" login "+strings.Join(login, " "))
			return nil
		},
		serverPort: func(string) int { return 0 },
		doltLogin:  func(string) (string, string) { return "daemon", rigAddLoginPassword },
		tempDir: func() (string, error) {
			events = append(events, "tempdir")
			return dir, nil
		},
		removeDir: func(path string) error {
			events = append(events, "remove "+path)
			return nil
		},
	}, &events, dir
}

func TestRigAddWorkspaceInitThenPush(t *testing.T) {
	t.Parallel()
	w, events, dir := fakeRigAddWorkspace(t, "http://gateway.test:7440")

	if err := w.run(context.Background(), "/town", "gastown", "gt"); err != nil {
		t.Fatalf("run() error = %v, want nil", err)
	}

	want := []string{"tempdir", "bd.real in " + dir + ": " + rigAddInitArgs + rigAddLoginArgs}
	want = append(want, rigAddTypeEvents(dir)...)
	want = append(want, "push /town", "remove "+dir)
	if !reflect.DeepEqual(*events, want) {
		t.Errorf("events = %q\nwant %q", *events, want)
	}
}

func TestRigAddWorkspaceBeadTypesFailure(t *testing.T) {
	t.Parallel()
	cause := errors.New("cause")
	custom := []string{"config", "set", "types.custom", constants.BeadsCustomTypes}
	w, events, dir := fakeRigAddWorkspace(t, "http://gateway.test:7440")
	w.bdReal = func(_ context.Context, _ string, argv, _ []string) error {
		if slices.Equal(argv, custom) {
			return cause
		}
		*events = append(*events, "bd.real "+strings.Join(argv, " "))
		return nil
	}
	err := w.run(context.Background(), "/town", "gastown", "gt")
	if err == nil || !errors.Is(err, cause) || !strings.Contains(err.Error(), "rig gastown") || !strings.Contains(err.Error(), "types.custom") || strings.Contains(err.Error(), rigAddLoginPassword) || strings.Contains(err.Error(), "BEADS_DOLT_") {
		t.Fatalf("run() error = %v, want rig gastown and types.custom wrapping the failure, no login variable or password", err)
	}
	if want := []string{"tempdir", "bd.real " + rigAddInitArgs, "remove " + dir}; !reflect.DeepEqual(*events, want) {
		t.Errorf("events = %q\nwant %q: no types.infra call and no push", *events, want)
	}
}

// failingRigAddPush is a push seam that records the call in events and fails with err.
func failingRigAddPush(events *[]string, err error) func(context.Context, string) (string, error) {
	return func(context.Context, string) (string, error) {
		*events = append(*events, "push")
		return "", err
	}
}

func TestRigAddWorkspaceInitPassesTownPort(t *testing.T) {
	t.Parallel()
	w, events, dir := fakeRigAddWorkspace(t, "http://gateway.test:7440")
	w.serverPort = func(townRoot string) int {
		if townRoot != "/town" {
			t.Errorf("serverPort(%q), want it asked about the town root", townRoot)
		}
		return 3307
	}

	if err := w.run(context.Background(), "/town", "gastown", "gt"); err != nil {
		t.Fatalf("run() error = %v, want nil", err)
	}

	want := []string{"tempdir", "bd.real in " + dir + ": init --prefix gt --database gastown --server --server-port 3307 --server-user daemon --force --skip-agents" + rigAddLoginArgs}
	want = append(want, rigAddTypeEvents(dir)...)
	want = append(want, "push /town", "remove "+dir)
	if !reflect.DeepEqual(*events, want) {
		t.Errorf("events = %q\nwant %q", *events, want)
	}
}

func TestRigAddWorkspaceInitServerUser(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		port       int
		user, want string
	}{
		{3307, "daemon", "init --prefix gt --database gastown --server --server-port 3307 --server-user daemon --force --skip-agents"},
		{0, "daemon", "init --prefix gt --database gastown --server --server-user daemon --force --skip-agents"},
		{0, "", "init --prefix gt --database gastown --server --force --skip-agents"},
	} {
		w, _, _ := fakeRigAddWorkspace(t, "http://gateway.test:7440")
		w.serverPort = func(string) int { return tc.port }
		w.doltLogin = func(string) (string, string) { return tc.user, "" }
		var got [][]string
		w.bdReal = func(_ context.Context, _ string, argv, _ []string) error { got = append(got, argv); return nil }
		if err := w.run(context.Background(), "/town", "gastown", "gt"); err != nil {
			t.Fatalf("port %d user %q: run() error = %v, want nil", tc.port, tc.user, err)
		}
		if g := strings.Join(got[0], " "); g != tc.want {
			t.Errorf("port %d user %q: bd.real argv = %q\nwant %q", tc.port, tc.user, g, tc.want)
		}
	}
}

func TestRigAddWorkspaceOff(t *testing.T) {
	t.Parallel()
	w, events, _ := fakeRigAddWorkspace(t, "")

	if err := w.run(context.Background(), "/town", "gastown", "gt"); err != nil {
		t.Fatalf("run() error = %v, want nil", err)
	}
	if len(*events) != 0 {
		t.Errorf("with no gateway, run made calls %q; want none (no temp workspace, no bd.real, no push)", *events)
	}
}

func TestRigAddWorkspacePushFails(t *testing.T) {
	t.Parallel()
	cause := errors.New("gateway answered 503")
	w, events, dir := fakeRigAddWorkspace(t, "http://gateway.test:7440")
	w.push = func(_ context.Context, _ string) (string, error) {
		*events = append(*events, "push")
		return "", cause
	}

	err := w.run(context.Background(), "/town", "gastown", "gt")
	if err == nil {
		t.Fatal("run() error = nil, want the push failure reported")
	}
	if !errors.Is(err, cause) {
		t.Errorf("run() error = %v, want it to wrap the push cause", err)
	}
	for _, want := range []string{"rig gastown", "pushing the workspace to the bd gateway", "retry it with `gt bd workspace push`"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("run() error = %q, want it to name %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "daemon") {
		t.Errorf("run() error = %q, want no daemon retry claimed: this change does not start one", err)
	}
	want := []string{"tempdir", "bd.real in " + dir + ": " + rigAddInitArgs + rigAddLoginArgs}
	want = append(want, rigAddTypeEvents(dir)...)
	want = append(want, "push", "remove "+dir)
	if !reflect.DeepEqual(*events, want) {
		t.Errorf("events = %q\nwant %q: the temp workspace is removed even after a failed push", *events, want)
	}
}

func TestRigAddWorkspacePushWorkspace(t *testing.T) {
	t.Parallel()
	cause := errors.New("gateway answered 503")
	t.Run("no gateway URL returns nil and never calls the push", func(t *testing.T) {
		t.Parallel()
		w, events, _ := fakeRigAddWorkspace(t, "")
		if err := w.pushWorkspace(context.Background(), "/town", "gastown"); err != nil || len(*events) != 0 {
			t.Errorf("pushWorkspace() = %v with events %q, want nil and no push", err, *events)
		}
	})
	t.Run("failing push names the rig and wraps the cause", func(t *testing.T) {
		t.Parallel()
		w, _, _ := fakeRigAddWorkspace(t, "http://gateway.test:7440")
		w.push = func(context.Context, string) (string, error) { return "", cause }
		err := w.pushWorkspace(context.Background(), "/town", "gastown")
		if !errors.Is(err, cause) || !strings.Contains(err.Error(), "rig gastown") || !strings.Contains(err.Error(), "`gt bd workspace push`") {
			t.Errorf("pushWorkspace() error = %v, want the rig named, the retry given and the cause wrapped", err)
		}
	})
	t.Run("nil pusher is refused, naming the pusher", func(t *testing.T) {
		t.Parallel()
		w, _, _ := fakeRigAddWorkspace(t, "http://gateway.test:7440")
		w.push = nil
		if err := w.pushWorkspace(context.Background(), "/town", "gastown"); err == nil || !strings.Contains(err.Error(), "pusher") {
			t.Errorf("pushWorkspace() error = %v, want an error naming the pusher", err)
		}
	})
}

func TestRigAddWorkspaceInitFailureGivesRetry(t *testing.T) {
	t.Parallel()
	cause := errors.New("cause")
	w, _, _ := fakeRigAddWorkspace(t, "http://gateway.test:7440")
	w.bdReal = func(context.Context, string, []string, []string) error { return cause }

	err := w.run(context.Background(), "/town", "gastown", "gt")
	if !errors.Is(err, cause) {
		t.Fatalf("run() error = %v, want it to wrap the bd.real failure", err)
	}
	for _, want := range []string{
		"rig gastown",
		"bd.real " + rigAddInitArgs,
		"from an empty directory",
		"BEADS_DIR set to that directory's .beads",
		"BD_ALLOW_NEW_DATABASE=1",
		"then `gt bd workspace push`",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("run() error = %q, want it to contain %q", err, want)
		}
	}
}

func TestRigAddWorkspaceInitFailureNamesDoltUser(t *testing.T) {
	t.Parallel()
	cause := errors.New("cause")
	for _, user := range []string{"daemon", "gt_rig_admin"} {
		t.Run(user, func(t *testing.T) {
			t.Parallel()
			w, _, _ := fakeRigAddWorkspace(t, "http://gateway.test:7440")
			w.doltLogin = func(string) (string, string) { return user, rigAddLoginPassword }
			w.bdReal = func(context.Context, string, []string, []string) error { return cause }

			err := w.run(context.Background(), "/town", "gastown", "gt")
			if !errors.Is(err, cause) {
				t.Fatalf("run() error = %v, want it to wrap the bd.real failure", err)
			}
			if !strings.Contains(err.Error(), "as Dolt user "+user+":") {
				t.Errorf("run() error = %q, want it to name the Dolt user %q", err, user)
			}
			if strings.Contains(err.Error(), rigAddLoginPassword) {
				t.Error("run() error carries the Dolt login password")
			}
		})
	}
}

func TestRigAddWorkspaceDoltLogin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, password string }{
		{"password set: runner gets the user and the password", rigAddLoginPassword},
		{"empty password: runner gets the user and no password", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, _, _ := fakeRigAddWorkspace(t, "http://gateway.test:7440")
			w.doltLogin = func(string) (string, string) { return "daemon", tc.password }
			var got []string
			w.bdReal = func(_ context.Context, _ string, _, vars []string) error { got = vars; return nil }
			if err := w.run(context.Background(), "/town", "gastown", "gt"); err != nil {
				t.Fatalf("run() error = %v, want nil", err)
			}
			want := []string{"BEADS_DOLT_SERVER_USER=daemon"}
			if tc.password != "" {
				want = append(want, "BEADS_DOLT_PASSWORD="+tc.password)
			}
			if !slices.Equal(got, want) {
				t.Error("runner login variables do not match the seam's user and password")
			}
		})
	}
}

func TestRigAddWorkspaceFromEnv(t *testing.T) {
	t.Parallel()
	const url = "http://gateway.test:7440"
	env := map[string]string{
		bdgateway.WorkspaceURLEnv:   url,
		bdgateway.WorkspaceTokenEnv: "/run/token",
	}
	w := processRigAddWorkspace(func(key string) string { return env[key] })

	if w.gatewayURL != url {
		t.Errorf("gatewayURL = %q, want the BD_GATEWAY_URL value %q", w.gatewayURL, url)
	}
	if w.push == nil || w.bdReal == nil || w.serverPort == nil || w.doltLogin == nil || w.tempDir == nil || w.removeDir == nil {
		t.Errorf("processRigAddWorkspace left the %s unwired", unwiredRigAddStep(w))
	}

	none := processRigAddWorkspace(func(string) string { return "" })
	if err := none.run(context.Background(), "/town", "gastown", "gt"); err != nil {
		t.Errorf("run() with no BD_GATEWAY_URL error = %v, want nil", err)
	}
	if none.gatewayURL != "" {
		t.Errorf("gatewayURL = %q with no BD_GATEWAY_URL, want empty", none.gatewayURL)
	}
}

func TestRigAddWorkspaceRefusals(t *testing.T) {
	t.Parallel()
	cause := errors.New("cause")
	tests := []struct {
		name       string
		breakSeam  func(w *rigAddWorkspace)
		wantErr    string
		wantEvents func(dir string) []string
	}{
		{
			name: "temp directory cannot be made",
			breakSeam: func(w *rigAddWorkspace) {
				w.tempDir = func() (string, error) { return "", cause }
			},
			wantErr:    "making the temporary workspace",
			wantEvents: func(string) []string { return nil },
		},
		{
			name: "bd.real init fails, so nothing is pushed",
			breakSeam: func(w *rigAddWorkspace) {
				w.bdReal = func(context.Context, string, []string, []string) error { return cause }
			},
			wantErr: "bd.real init",
			wantEvents: func(dir string) []string {
				return []string{"tempdir", "remove " + dir}
			},
		},
		{
			name: "temp directory cannot be removed after a good push",
			breakSeam: func(w *rigAddWorkspace) {
				w.removeDir = func(string) error { return cause }
			},
			wantErr: "removing the temporary workspace",
			wantEvents: func(dir string) []string {
				return append(append([]string{"tempdir", "bd.real in " + dir + ": " + rigAddInitArgs + rigAddLoginArgs}, rigAddTypeEvents(dir)...), "push /town")
			},
		},
		{
			name: "no pusher wired while a gateway is set",
			breakSeam: func(w *rigAddWorkspace) {
				w.push = nil
			},
			wantErr:    "pusher",
			wantEvents: func(string) []string { return nil },
		},
		{
			name: "no bd.real runner wired while a gateway is set",
			breakSeam: func(w *rigAddWorkspace) {
				w.bdReal = nil
			},
			wantErr:    "bd.real runner",
			wantEvents: func(string) []string { return nil },
		},
		{
			name: "no server port source wired while a gateway is set",
			breakSeam: func(w *rigAddWorkspace) {
				w.serverPort = nil
			},
			wantErr:    "server port",
			wantEvents: func(string) []string { return nil },
		},
		{
			name:       "no Dolt login wired while a gateway is set",
			breakSeam:  func(w *rigAddWorkspace) { w.doltLogin = nil },
			wantErr:    "Dolt login",
			wantEvents: func(string) []string { return nil },
		},
		{
			name: "no temp directory maker wired while a gateway is set",
			breakSeam: func(w *rigAddWorkspace) {
				w.tempDir = nil
			},
			wantErr:    "temp directory",
			wantEvents: func(string) []string { return nil },
		},
		{
			name: "no temp directory remover wired while a gateway is set",
			breakSeam: func(w *rigAddWorkspace) {
				w.removeDir = nil
			},
			wantErr:    "temp directory remover",
			wantEvents: func(string) []string { return nil },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, events, dir := fakeRigAddWorkspace(t, "http://gateway.test:7440")
			tt.breakSeam(&w)

			err := w.run(context.Background(), "/town", "gastown", "gt")
			if err == nil {
				t.Fatalf("run() error = nil, want an error containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("run() error = %q, want it to contain %q", err, tt.wantErr)
			}
			if want := tt.wantEvents(dir); !reflect.DeepEqual(*events, want) {
				t.Errorf("events = %q\nwant %q", *events, want)
			}
		})
	}
}

func TestRigAddWorkspaceBdRealInit(t *testing.T) {
	t.Parallel()
	cause := errors.New("cause")
	gtExe := func() (string, error) { return "/opt/gt/bin/gt", nil }
	argv := []string{"init", "--database", "gastown"}
	loginVars := []string{"BEADS_DOLT_SERVER_USER=daemon", "BEADS_DOLT_PASSWORD=" + rigAddLoginPassword}
	tests := []struct {
		name      string
		canceled  bool
		login     []string
		inherited []string
		locate    func() (string, error)
		run       func(*exec.Cmd) error
		wantErr   string
		wantRun   bool
	}{
		{
			name:    "gt cannot be located, so bd.real is not started",
			locate:  func() (string, error) { return "", cause },
			run:     func(*exec.Cmd) error { return nil },
			wantErr: "finding gt to locate bd.real",
		},
		{
			name:     "caller's context already canceled, so bd.real is not started",
			canceled: true,
			locate:   gtExe,
			run:      func(*exec.Cmd) error { return nil },
			wantErr:  "not started",
		},
		{
			name:    "bd.real exits with an error, named by its command",
			locate:  gtExe,
			run:     func(*exec.Cmd) error { return cause },
			wantErr: "bd.real init",
			wantRun: true,
		},
		{
			name:    "bd.real runs beside gt in the workspace",
			locate:  gtExe,
			run:     func(*exec.Cmd) error { return nil },
			wantRun: true,
		},
		{
			name:    "empty password: inherited Dolt password stripped",
			login:   []string{"BEADS_DOLT_SERVER_USER=daemon"},
			locate:  gtExe,
			run:     func(*exec.Cmd) error { return nil },
			wantRun: true,
		},
		{
			name:    "database rig add created: bd.real may migrate it",
			locate:  gtExe,
			run:     func(*exec.Cmd) error { return nil },
			wantRun: true,
		},
		{
			name:      "inherited BD_ALLOW_REMOTE_MIGRATE=0 replaced by the opt-in",
			inherited: []string{"BD_ALLOW_REMOTE_MIGRATE=0"},
			locate:    gtExe,
			run:       func(*exec.Cmd) error { return nil },
			wantRun:   true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.canceled {
				cancel()
			}
			login := loginVars
			if tt.login != nil {
				login = tt.login
			}
			var started *exec.Cmd
			err := bdRealInit(ctx, tt.locate, func(cmd *exec.Cmd) error {
				started = cmd
				return tt.run(cmd)
			}, append([]string{"PATH=/usr/bin", "BEADS_DOLT_PASSWORD=inherited-" + rigAddLoginPassword}, tt.inherited...), dir, argv, login)

			if err != nil && strings.Contains(err.Error(), rigAddLoginPassword) {
				t.Fatal("bdRealInit() error carries the Dolt login password")
			}
			if tt.wantErr == "" && err != nil {
				t.Fatalf("bdRealInit() error = %v, want nil", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("bdRealInit() error = %v, want it to contain %q", err, tt.wantErr)
			}
			if tt.wantErr == "bd.real init" && !errors.Is(err, cause) {
				t.Errorf("bdRealInit() error = %v, want it to wrap the bd.real failure", err)
			}
			if tt.canceled && !errors.Is(err, context.Canceled) {
				t.Errorf("bdRealInit() error = %v, want it to wrap context.Canceled", err)
			}
			if !tt.wantRun {
				if started != nil {
					t.Errorf("bd.real was started, want it not started")
				}
				return
			}
			if got, want := started.Path, "/opt/gt/bin/bd.real"; got != want {
				t.Errorf("bd.real path = %q, want %q", got, want)
			}
			if !reflect.DeepEqual(started.Args[1:], argv) {
				t.Errorf("bd.real args = %q, want %q", started.Args[1:], argv)
			}
			if started.Dir != dir {
				t.Errorf("bd.real dir = %q, want the temp workspace %q", started.Dir, dir)
			}
			for _, want := range append([]string{"BEADS_DIR=" + filepath.Join(dir, ".beads"), "BD_ALLOW_NEW_DATABASE=1", "BD_ALLOW_REMOTE_MIGRATE=1"}, login...) {
				if !slices.Contains(started.Env, want) {
					t.Errorf("bd.real child lacks the variable %s", strings.SplitN(want, "=", 2)[0])
				}
			}
			for _, entry := range started.Env {
				if strings.HasPrefix(entry, "BEADS_DOLT_PASSWORD=") && !slices.Contains(login, entry) {
					t.Error("bd.real child kept an inherited BEADS_DOLT_PASSWORD")
				}
				if strings.HasPrefix(entry, "BD_ALLOW_REMOTE_MIGRATE=") && entry != "BD_ALLOW_REMOTE_MIGRATE=1" {
					t.Error("bd.real child kept an inherited BD_ALLOW_REMOTE_MIGRATE")
				}
			}
		})
	}
}
