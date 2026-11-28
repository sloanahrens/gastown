package cloudledger_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/cloudledger"
)

func TestRefreshOffDir(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	off := cloudledger.Release{At: now.Add(-time.Minute), Action: "skip", Reason: "app_off"}
	boom := errors.New("boom")
	for _, tc := range []struct {
		name    string
		src     fakeSource
		want    []string
		wantErr error
	}{
		{"good read writes the off apps", fakeSource{apps: []string{"alpha", "beta"}, last: map[string]cloudledger.Release{"alpha": off, "beta": off}}, []string{"alpha.off", "beta.off"}, nil},
		{"partial read error writes the app it confirmed", fakeSource{apps: []string{"bad", "good"}, last: map[string]cloudledger.Release{"good": off}, lastErr: map[string]error{"bad": boom}}, []string{"good.off"}, boom},
		{"total read error empties the directory", fakeSource{appsErr: boom}, nil, boom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := offDir(t)
			ready, err := cloudledger.RefreshOffDir(context.Background(), tc.src, dir, now)
			if !ready || !errors.Is(err, tc.wantErr) {
				t.Fatalf("RefreshOffDir = %v, %v; want ready and %v", ready, err, tc.wantErr)
			}
			if got := entryNames(t, dir); !slices.Equal(got, tc.want) {
				t.Errorf("markers = %v, want %v", got, tc.want)
			}
		})
	}
	t.Run("a failed write is not ready and keeps both errors", func(t *testing.T) {
		t.Parallel()
		file := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		ready, err := cloudledger.RefreshOffDir(context.Background(), fakeSource{appsErr: boom}, filepath.Join(file, "off"), now)
		if ready || !errors.Is(err, boom) {
			t.Fatalf("RefreshOffDir = %v, %v; want not ready and the read error joined", ready, err)
		}
	})
}
