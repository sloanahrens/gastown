package land

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/steveyegge/gastown/internal/authorkind"
)

// TestBirdReviewsTable is gt-4mvxr4's acceptance.
func TestBirdReviewsTable(t *testing.T) {
	t.Parallel()
	at := omStatsAt(16, 10, 0, 0)
	cases := []struct {
		name    string
		records []ReviewRecord
		want    []BirdReview
	}{
		{"crew verdicts newest first", []ReviewRecord{
			{BeadID: "gt-old", Branch: "crew/owl/1", AuthorKind: authorkind.Crew, Verdict: VerdictRequestChanges, At: at},
			{BeadID: "gt-ok", Branch: "crew/owl/2", AuthorKind: authorkind.Crew, Verdict: VerdictApprove, At: at.Add(time.Hour)},
			{BeadID: "gt-new", Branch: "crew/owl/3", AuthorKind: authorkind.Crew, Verdict: VerdictRequestChanges, At: at.Add(2 * time.Hour)},
			{BeadID: "gt-new", Branch: "crew/owl/4", AuthorKind: authorkind.Crew, Verdict: VerdictRequestChanges, At: at.Add(3 * time.Hour)},
			{BeadID: "gt-goose", Branch: "crew/goose/1", Verdict: VerdictApprove, At: at},
		}, []BirdReview{{Name: "goose", Approvals: 1, Rejected: []string{}}, {Name: "owl", Approvals: 1, Rejected: []string{"gt-new", "gt-new", "gt-old"}}}},
		{"excluded kinds, no bird and before since; exactly at since counts", []ReviewRecord{
			{BeadID: "gt-pug", Branch: "polecat/pug/1", AuthorKind: authorkind.Polecat, Verdict: VerdictRequestChanges, At: at},
			{BeadID: "gt-ov", Branch: "crew/overseer/1", Verdict: VerdictRequestChanges, At: at},
			{BeadID: "gt-none", Branch: "crew/", AuthorKind: authorkind.Crew, Verdict: VerdictApprove, At: at},
			{BeadID: "gt-early", Branch: "crew/owl/1", AuthorKind: authorkind.Crew, Verdict: VerdictRequestChanges, At: at.Add(-time.Nanosecond)},
			{BeadID: "gt-edge", Branch: "crew/owl/2", AuthorKind: authorkind.Crew, Verdict: VerdictRequestChanges, At: at},
		}, []BirdReview{{Name: "owl", Rejected: []string{"gt-edge"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := BirdReviews(strings.NewReader(omStatsRecords(t, tc.records...)), at)
			if err != nil {
				t.Fatalf("BirdReviews: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("BirdReviews = %#v, want %#v", got, tc.want)
			}
		})
	}
}

// TestBirdReviewsReturnsReadError: a failing reader returns its error and no rows.
func TestBirdReviewsReturnsReadError(t *testing.T) {
	t.Parallel()
	if got, err := BirdReviews(iotest.ErrReader(errors.New("boom")), time.Time{}); err == nil || !strings.Contains(err.Error(), "boom") || got != nil {
		t.Errorf("BirdReviews = %v, %v; want nil rows and the read error", got, err)
	}
}
