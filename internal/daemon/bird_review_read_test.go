package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/authorkind"
	"github.com/steveyegge/gastown/internal/land"
)

func TestRecentBirdReviewsTable(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		setup   func(t *testing.T, town string)
		want    []land.BirdReview
		wantErr error
	}{
		{"missing log", func(*testing.T, string) {}, nil, nil},
		{"outside window", func(t *testing.T, town string) {
			for _, row := range []land.ReviewRecord{
				{BeadID: "gt-old", Branch: "crew/owl/1", AuthorKind: authorkind.Crew, Verdict: land.VerdictRequestChanges, At: now.Add(-7*24*time.Hour - time.Second)},
				{BeadID: "gt-new", Branch: "crew/owl/2", AuthorKind: authorkind.Crew, Verdict: land.VerdictRequestChanges, At: now.Add(-time.Hour)},
			} {
				if err := land.TownReviewsFile(town).Append(row); err != nil {
					t.Fatalf("Append: %v", err)
				}
			}
		}, []land.BirdReview{{Name: "owl", Rejected: []string{"gt-new"}}}, nil},
		{"open fails", func(t *testing.T, town string) {
			path := land.TownReviewsFile(town).Path
			if err := os.MkdirAll(filepath.Dir(filepath.Dir(path)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Dir(path), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, nil, syscall.ENOTDIR},
		{"read fails", func(t *testing.T, town string) {
			if err := os.MkdirAll(land.TownReviewsFile(town).Path, 0o700); err != nil {
				t.Fatal(err)
			}
		}, nil, syscall.EISDIR},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			tc.setup(t, town)
			got, err := recentBirdReviews(town, now)
			if !errors.Is(err, tc.wantErr) || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("recentBirdReviews = %#v, %v; want %#v, %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}
