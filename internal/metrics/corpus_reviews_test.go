package metrics

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

// reviewsStore answers ShowMultiple from notes by id, or fails with err. Only
// ShowMultiple is read, so the embedded BeadStore stays nil.
type reviewsStore struct {
	BeadStore
	notes map[string]string
	err   error
}

func (s reviewsStore) ShowMultiple(ids []string) (map[string]*beads.Issue, error) {
	if s.err != nil {
		return nil, s.err
	}
	found := map[string]*beads.Issue{}
	for _, id := range ids {
		if notes, ok := s.notes[id]; ok {
			found[id] = &beads.Issue{ID: id, Notes: notes}
		}
	}
	return found, nil
}

// reviewsLog is the review log of the test town, at the path buildReviewsTable reads.
func reviewsLog() string {
	return filepath.Join("/town", ".runtime", "landings", land.ReviewsFileName)
}

// reviewsEnv is a town whose review log holds lines and whose bead store is store.
func reviewsEnv(store BeadStore, lines ...string) Env {
	return Env{Town: "/town", Beads: func(context.Context, string) BeadStore { return store },
		ReadFile: func(name string) ([]byte, error) {
			if name != reviewsLog() {
				return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
			}
			return []byte(strings.Join(lines, "\n") + "\n"), nil
		}}
}

// gastownRow is the row of a gastown review with the author columns given.
func gastownRow(bead, attempt, score, verdict, at, author, kind string) Row {
	return Row{"bead": bead, "rig": "gastown", "attempt": attempt, "score": score,
		"verdict": verdict, "at": at, "author": author, "author_kind": kind}
}

func TestCorpusReviewsOneRowPerAttemptInLogOrder(t *testing.T) {
	t.Parallel()
	header, rows, err := buildReviewsTable(reviewsEnv(reviewsStore{},
		`{"bead":"gt-a1","rig":"gastown","attempt":1,"score":0.9,"verdict":"approve","at":"2026-12-20T10:00:00Z"}`,
		`{"bead":"gt-a1","rig":"gastown","at":"2026-12-20T10:30:00Z","followup_queue":{"findings":[{"title":"x"}]}}`,
		`{"bead":"gt-b2","rig":"gastown","attempt":1,"score":0.4,"verdict":"request_changes","at":"2026-12-21T09:00:00Z"}`,
		`{"bead":"gt-b2","rig":"gastown","attempt":2,"score":1,"verdict":"approve","at":"2026-12-21T11:00:00Z"}`,
	))
	wantHeader := []string{"bead", "rig", "attempt", "score", "verdict", "at", "author", "author_kind"}
	want := []Row{
		gastownRow("gt-a1", "1", "0.9", "approve", "2026-12-20T10:00:00Z", "", AuthorKindUnknown),
		gastownRow("gt-b2", "1", "0.4", "request_changes", "2026-12-21T09:00:00Z", "", AuthorKindUnknown),
		gastownRow("gt-b2", "2", "1", "approve", "2026-12-21T11:00:00Z", "", AuthorKindUnknown),
	}
	if err != nil || !slices.Equal(header, wantHeader) || !reflect.DeepEqual(rows, want) {
		t.Fatalf("header %v, rows %v, err %v; want %v and %v", header, rows, err, wantHeader, want)
	}
}

func TestCorpusReviewsAuthorComesFromTheBeadsBranch(t *testing.T) {
	t.Parallel()
	store := reviewsStore{notes: map[string]string{"gt-p1": "Branch: polecat/slit/gt-p1"}}
	_, rows, err := buildReviewsTable(reviewsEnv(store,
		`{"bead":"gt-p1","rig":"gastown","attempt":1,"score":0.9,"verdict":"approve","at":"2026-12-20T10:00:00Z"}`,
		`{"bead":"gt-x9","rig":"gastown","attempt":1,"score":0.9,"verdict":"approve","at":"2026-12-20T11:00:00Z"}`,
	))
	want := []Row{
		gastownRow("gt-p1", "1", "0.9", "approve", "2026-12-20T10:00:00Z", "slit", AuthorKindPolecat),
		gastownRow("gt-x9", "1", "0.9", "approve", "2026-12-20T11:00:00Z", "", AuthorKindUnknown),
	}
	if err != nil || !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows = %v, err = %v; want %v", rows, err, want)
	}
}

func TestCorpusReviewsDropsALineThatDoesNotParse(t *testing.T) {
	t.Parallel()
	_, rows, err := buildReviewsTable(reviewsEnv(reviewsStore{},
		`{"bead":"gt-a1","rig":"gastown","attempt":1,"score":0.9,"verdict":"approve","at":"2026-12-20T10:00:00Z"}`,
		`{"bead":"gt-b2","rig":"gastown","attempt":1,"score":0.9,"verdict":"approve"`,
	))
	if err != nil || len(rows) != 1 || rows[0]["bead"] != "gt-a1" {
		t.Fatalf("rows = %v, err = %v; want only gt-a1", rows, err)
	}
}

func TestCorpusReviewsRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	const good = `{"bead":"gt-a1","rig":"gastown","attempt":1,"score":0.9,"verdict":"approve","at":"2026-12-20T10:00:00Z"}`
	const outside = `{"bead":"gt-a1","rig":"../gastown","attempt":1,"score":0.9,"verdict":"approve","at":"2026-12-20T10:00:00Z"}`
	missing := Env{Town: "/town", ReadFile: func(name string) ([]byte, error) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}}
	for _, tc := range []struct {
		name string
		env  Env
	}{
		{"no review log", missing},
		{"bead store read fails", reviewsEnv(reviewsStore{err: errors.New("dolt down")}, good)},
		{"rig outside the town", reviewsEnv(reviewsStore{}, outside)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, _, err := buildReviewsTable(tc.env); err == nil || !strings.Contains(err.Error(), reviewsLog()) {
				t.Fatalf("err = %v, want an error naming %s", err, reviewsLog())
			}
		})
	}
}
