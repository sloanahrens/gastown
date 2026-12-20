package cmd

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

var renewTestNotCert = []byte("not a certificate")
var renewTestBadBlock = []byte("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n")
var renewTestNil []byte
var renewTestZero time.Time
var renewTestNotAfter = time.Unix(1<<31-1, 0)
var errRenewDenied = errors.New("denied")
var errRenewFailed = errors.New("renew failed")
var renewTestReadNotCert = func(string) ([]byte, error) { return renewTestNotCert, nil }
var renewTestReadBadBlock = func(string) ([]byte, error) { return renewTestBadBlock, nil }
var renewTestReadDenied = func(string) ([]byte, error) { return renewTestNil, errRenewDenied }
var renewTestRenewErr = func(context.Context) (time.Time, error) { return renewTestZero, errRenewFailed }

// TestTownDeployerRenewLoginFirst drives runTownDeployerRenewIn with the production
// login check on a not-due certificate: the refusal comes before any file read.
func TestTownDeployerRenewLoginFirst(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 9, 12, 0, 0, time.UTC)
	notDueCert := applyRenewPEM(t, time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC))
	for _, tc := range []struct{ name, identity, login, wantErr string }{
		{"ops as the deployer account is refused before the due check", "ops", reissueDeployerUser, "renews gt-deployer-apply only"},
		{"apply as another login is refused before the due check", "apply", "someone", "renews only as the deployer account"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads, renewed := 0, false
			env := townDeployerRenewEnv{
				identity: tc.identity, window: 480 * time.Hour, ifDue: true,
				getenv: func(string) string { return "" }, home: func() (string, error) { return "/home/example", nil },
				now: func() time.Time { return now }, out: &strings.Builder{},
				readFile: func(string) ([]byte, error) { reads++; return notDueCert, nil },
				allowed:  townDeployerRenewAllowed(deployerUser(tc.login, "1000")),
				renew:    func(context.Context) (time.Time, error) { renewed = true; return time.Time{}, nil },
			}
			err := runTownDeployerRenewIn(t.Context(), env)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || reads != 0 || renewed {
				t.Fatalf("err=%v reads=%d renewed=%v; want a refusal containing %q with no file read and no renewal", err, reads, renewed, tc.wantErr)
			}
		})
	}
	t.Run("an identity with no login check is refused", func(t *testing.T) {
		t.Parallel()
		if err := townDeployerRenewAllowed(deployerUser("robin", "1000"))("policy"); err == nil {
			t.Error("an identity with no login check was allowed")
		}
	})
}

func TestTownDeployerRenew(t *testing.T) {
	t.Parallel()
	certPEM := deployerTestCertificate(t, "gt-deployer-ops")
	notDue, due := renewTestNotAfter.Add(-30*24*time.Hour), renewTestNotAfter.Add(-10*24*time.Hour)
	renewed := time.Date(2038, 1, 25, 0, 0, 0, 0, time.UTC)
	rows := []struct {
		name             string
		now              time.Time
		ifDue            bool
		mutate           func(*townDeployerRenewEnv)
		wantOut, wantErr string
		wantCall         bool
	}{
		{"not due with --if-due prints the date and does not call renew", notDue, true, func(*townDeployerRenewEnv) {}, "gt-deployer-ops not due until 2038-01-19\n", "", false},
		{"due calls renew and prints the new date", due, true, func(*townDeployerRenewEnv) {}, "renewed gt-deployer-ops until 2038-01-25\n", "", true},
		{"without --if-due a not-due certificate still calls renew", notDue, false, func(*townDeployerRenewEnv) {}, "renewed gt-deployer-ops until 2038-01-25\n", "", true},
		{"a file that is not a certificate is an error naming the file", notDue, false, func(e *townDeployerRenewEnv) { e.readFile = renewTestReadNotCert }, "", "gt-deployer-ops.crt", false},
		{"a certificate block that does not parse is an error naming the file", notDue, false, func(e *townDeployerRenewEnv) { e.readFile = renewTestReadBadBlock }, "", "gt-deployer-ops.crt", false},
		{"--identity policy is refused", notDue, false, func(e *townDeployerRenewEnv) { e.identity = "policy" }, "", "apply renews in the deployer runner", false},
		{"--window 1h is refused", notDue, false, func(e *townDeployerRenewEnv) { e.window = time.Hour }, "", "--window", false},
		{"a window over 30 days is refused", notDue, false, func(e *townDeployerRenewEnv) { e.window = 31 * 24 * time.Hour }, "", "--window", false},
		{"refused inside a pod", notDue, false, func(e *townDeployerRenewEnv) { e.getenv = func(string) string { return "10.0.0.1" } }, "", "refuses inside a pod", false},
		{"a nil renew returns the not-wired error", notDue, false, func(e *townDeployerRenewEnv) { e.renew = nil }, "", "the renewal is not wired", false},
		{"a missing login check is refused, not skipped", notDue, false, func(e *townDeployerRenewEnv) { e.allowed = nil }, "", "the login check is not wired", false},
		{"an unreadable certificate is an error naming the file", notDue, false, func(e *townDeployerRenewEnv) { e.readFile = renewTestReadDenied }, "", "gt-deployer-ops.crt", false},
		{"a home directory error is returned", notDue, false, func(e *townDeployerRenewEnv) { e.home = func() (string, error) { return "", errors.New("no home") } }, "", "no home", false},
		{"a renew error is returned", notDue, false, func(e *townDeployerRenewEnv) { e.renew = renewTestRenewErr }, "", "renew failed", false},
		{"a print failure is returned", notDue, true, func(e *townDeployerRenewEnv) { e.out = failingDeployerWriter{} }, "", "write refused", false},
		{"a print failure after renewal is returned", due, true, func(e *townDeployerRenewEnv) { e.out = failingDeployerWriter{} }, "", "write refused", true},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			called := false
			var out strings.Builder
			env := townDeployerRenewEnv{
				identity: "ops", window: 480 * time.Hour, ifDue: tc.ifDue,
				getenv: func(string) string { return "" }, home: func() (string, error) { return "/home/example", nil },
				now: func() time.Time { return tc.now }, readFile: func(string) ([]byte, error) { return certPEM, nil },
				allowed: func(string) error { return nil },
				renew:   func(context.Context) (time.Time, error) { called = true; return renewed, nil }, out: &out,
			}
			tc.mutate(&env)
			err := runTownDeployerRenewIn(context.Background(), env)
			if (err != nil) != (tc.wantErr != "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) || called != tc.wantCall || out.String() != tc.wantOut {
				t.Fatalf("called=%v out=%q err=%v; want called=%v out=%q err containing %q", called, out.String(), err, tc.wantCall, tc.wantOut, tc.wantErr)
			}
		})
	}
	t.Run("certDue at exactly the window is due and one second over is not", func(t *testing.T) {
		t.Parallel()
		window := 480 * time.Hour
		_, atWindow, err := certDue(certPEM, renewTestNotAfter.Add(-window), window)
		_, over, err2 := certDue(certPEM, renewTestNotAfter.Add(-window-time.Second), window)
		if err != nil || err2 != nil || !atWindow || over {
			t.Fatalf("atWindow=%v over=%v err=%v %v", atWindow, over, err, err2)
		}
	})
	f := townDeployerRenewCmd.Flags()
	if f.Lookup("identity") == nil || len(f.Lookup("identity").Annotations) == 0 || f.Lookup("if-due") == nil || f.Lookup("window") == nil || f.Lookup("window").DefValue != "480h0m0s" {
		t.Fatal("renew flags are missing or misdefaulted")
	}
}
