package cmd

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/imagevalues"
)

var dnsTestStart = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

// dnsTest fakes registryDNSWait's lookup, sleep, clock and environment read;
// answers serves one entry per lookup, the last repeating.
type dnsTest struct {
	answers   [][]string
	lookupErr error
	sleepErr  error
	kubeHost  string
	now       time.Time
	names     []string
	slept     time.Duration
}

func (d *dnsTest) wait() func(context.Context, string) error {
	return registryDNSWait(func(_ context.Context, name string) ([]string, error) {
		d.names = append(d.names, name)
		if d.lookupErr != nil {
			return nil, d.lookupErr
		}
		return d.answers[min(len(d.names), len(d.answers))-1], nil
	}, func(_ context.Context, dur time.Duration) error {
		d.slept += dur
		d.now = d.now.Add(dur)
		return d.sleepErr
	}, func() time.Time { return d.now }, func(string) string { return d.kubeHost })
}

// TestUpdateImagesPruneDNSWait: in a pod loopback answers then a cluster
// address let the prune plan; outside a pod no lookup is made; loopback or
// lookup errors for two minutes fail naming host and answer with no request.
func TestUpdateImagesPruneDNSWait(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, host string
		d          *dnsTest
		wantErr    []string
		lookups    int
		slept      time.Duration
	}{
		{"in pod recovers", "forgejo:3000", &dnsTest{answers: [][]string{{"127.0.0.1"}, {"127.0.0.1", "10.0.0.5"}}, kubeHost: "10.0.0.1"}, nil, 2, updateImagesDNSRetry},
		{"outside pod", "forgejo.test", &dnsTest{answers: [][]string{{"127.0.0.1"}}}, nil, 0, 0},
		{"loopback answer", "forgejo.test", &dnsTest{answers: [][]string{{"127.0.0.1"}}, kubeHost: "10.0.0.1"}, []string{"forgejo.test", "127.0.0.1"}, 25, updateImagesDNSLimit},
		{"lookup error", "forgejo.test", &dnsTest{answers: [][]string{{}}, lookupErr: errors.New("no such host"), kubeHost: "10.0.0.1"}, []string{"forgejo.test", "no such host"}, 25, updateImagesDNSLimit},
		{"sleep error", "forgejo.test", &dnsTest{answers: [][]string{{"127.0.0.1"}}, sleepErr: errors.New("sleep failed"), kubeHost: "10.0.0.1"}, []string{"sleep failed"}, 1, updateImagesDNSRetry},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.d.now = dnsTestStart
			reg := pruneTestPopulated()
			seams := pruneTestSeams(reg)
			seams.Registry = func(string) (imagevalues.Registry, error) {
				return imagevalues.Registry{Scheme: "https", Host: tc.host, Owner: testUpdateImagesOwner}, nil
			}
			seams.WaitRegistryDNS = tc.d.wait()
			_, err := runUpdateImagesPruneCmd(t, seams)
			if tc.wantErr == nil && err != nil {
				t.Fatalf("prune: %v", err)
			}
			if tc.wantErr != nil {
				if err == nil {
					t.Fatal("prune with unresolved DNS succeeded")
				}
				for _, w := range tc.wantErr {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("error %q does not name %q", err, w)
					}
				}
			}
			if sent := len(reg.methods) > 0; sent != (tc.wantErr == nil) {
				t.Errorf("sent %d requests, want sent=%v", len(reg.methods), tc.wantErr == nil)
			}
			if len(tc.d.names) != tc.lookups || tc.d.slept != tc.slept {
				t.Errorf("lookups=%d slept=%s, want %d, %s", len(tc.d.names), tc.d.slept, tc.lookups, tc.slept)
			}
			for _, n := range tc.d.names {
				if n != strings.Split(tc.host, ":")[0] {
					t.Errorf("looked up %q, want the host without port", n)
				}
			}
		})
	}
}

// TestRegistryDNSWaitCanceledContext: a canceled context ends the wait with its
// error.
func TestRegistryDNSWaitCanceledContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	wait := registryDNSWait(func(context.Context, string) ([]string, error) { return []string{"127.0.0.1"}, nil },
		func(context.Context, time.Duration) error { return nil },
		func() time.Time { return dnsTestStart }, func(string) string { return "10.0.0.1" })
	if err := wait(ctx, "forgejo"); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}
