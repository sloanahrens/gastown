package cmd

import (
	"context"
	"fmt"
	"net"
	"os"
	"time"
)

const (
	updateImagesDNSRetry  = 5 * time.Second
	updateImagesDNSLimit  = 2 * time.Minute
	updateImagesDNSPodEnv = "KUBERNETES_SERVICE_HOST"
)

// registryDNSSleep waits d or until ctx is canceled.
func registryDNSSleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// registryDNSWait builds the prune's wait for cluster DNS over injected lookup,
// sleep, clock and environment read. Outside a pod it does nothing; in a pod it
// retries every updateImagesDNSRetry up to updateImagesDNSLimit while lookup
// errors or answers only loopback, then fails naming host and last answer. A
// canceled context ends it with its error.
func registryDNSWait(lookup func(context.Context, string) ([]string, error), sleep func(context.Context, time.Duration) error, now func() time.Time, getenv func(string) string) func(context.Context, string) error {
	return func(ctx context.Context, host string) error {
		if getenv(updateImagesDNSPodEnv) == "" {
			return nil
		}
		name := host
		if h, _, err := net.SplitHostPort(host); err == nil {
			name = h
		}
		deadline := now().Add(updateImagesDNSLimit)
		for {
			addrs, err := lookup(ctx, name)
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			for _, a := range addrs {
				if ip := net.ParseIP(a); err == nil && ip != nil && !ip.IsLoopback() {
					return nil
				}
			}
			if !now().Before(deadline) {
				last := fmt.Sprint(addrs)
				if err != nil {
					last = err.Error()
				}
				return fmt.Errorf("cluster DNS for %s has no cluster address after %s: last answer: %s", host, updateImagesDNSLimit, last)
			}
			if err := sleep(ctx, updateImagesDNSRetry); err != nil {
				return err
			}
		}
	}
}

// waitForRegistryDNS is the production wait over the system resolver.
func waitForRegistryDNS(ctx context.Context, host string) error {
	return registryDNSWait(net.DefaultResolver.LookupHost, registryDNSSleep, time.Now, os.Getenv)(ctx, host)
}
