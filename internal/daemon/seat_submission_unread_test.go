package daemon

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/git"
)

// TestSeatSubmissionUnreadCount: two passes whose origin read of the
// submission fails record a count of two carrying the error text, and the
// retry logs the seat and the error; a later pass that writes the block, or
// gets origin's refusal, clears the count (gt-qmwe3r).
func TestSeatSubmissionUnreadCount(t *testing.T) {
	t.Parallel()
	const otherHead = "fedcba9876543210fedcba9876543210fedcba98"
	readFailure := errors.New("could not resolve host: origin")
	tests := []struct {
		name string
		refs []git.RemoteRef
	}{
		{"a pass that writes the block", []git.RemoteRef{{Name: "refs/heads/" + endBranch, Hash: endSubmittedHead}}},
		{"a pass origin refuses", []git.RemoteRef{{Name: "refs/heads/" + endBranch, Hash: otherHead}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			seedSeatBead(t, f, "")
			writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")
			var logs strings.Builder
			f.host.d.logger = log.New(&logs, "", 0)
			f.origin.originRefs, f.origin.originErr = nil, readFailure
			f.host.applySeatOutbox(endRig, endPolecat, endBead) // the first failed read
			f.host.applySeatOutbox(endRig, endPolecat, endBead) // the retried read, which fails again
			rec, ok, err := readAppliedSeatOutbox(f.town, endRig, endPolecat)
			if err != nil || !ok || rec.ReadFails != 2 || !strings.Contains(rec.ReadError, readFailure.Error()) {
				t.Fatalf("record = %+v (ok %v, err %v), want two failures carrying %q", rec, ok, err, readFailure)
			}
			if logged := logs.String(); !strings.Contains(logged, endRig+"/"+endPolecat) || !strings.Contains(logged, readFailure.Error()) {
				t.Errorf("retry log %q does not name the seat and the error", logged)
			}
			f.origin.originRefs, f.origin.originErr = tt.refs, nil
			if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
				t.Fatalf("clearing pass reason = %q, want none", reason)
			}
			rec, ok, err = readAppliedSeatOutbox(f.town, endRig, endPolecat)
			if err != nil || !ok || rec.ReadFails != 0 || rec.ReadError != "" {
				t.Errorf("record after the clearing pass = %+v (ok %v, err %v), want no failure", rec, ok, err)
			}
		})
	}
}

// TestUnreadSeatSubmissions: a record counting two failed reads is listed with
// its seat, bead and error, one counting a single failed read is not, and a
// missing store is an empty list; an undecodable record and a directory that
// cannot be listed are each an error.
func TestUnreadSeatSubmissions(t *testing.T) {
	t.Parallel()
	t.Run("a count of two is listed and a count of one is not", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		writeRawFile(t, recordPath(t, town, "gastown", "twice"), `{"bead":"gt-two","read_fails":2,"read_error":"could not resolve host: origin"}`)
		writeRawFile(t, recordPath(t, town, "gastown", "once"), `{"bead":"gt-one","read_fails":1}`)
		writeRawFile(t, filepath.Join(appliedSeatOutboxDir(town), "gastown", "twice.json.tmp"), "{") // an atomic write's temp file
		got, err := unreadSeatSubmissions(town)
		if err != nil {
			t.Fatalf("unreadSeatSubmissions: %v", err)
		}
		want := unreadSeatSubmission{Rig: "gastown", Polecat: "twice", Bead: "gt-two", Error: "could not resolve host: origin"}
		if len(got) != 1 || got[0] != want {
			t.Errorf("unreadSeatSubmissions = %+v, want only %+v", got, want)
		}
		if got, err := unreadSeatSubmissions(t.TempDir()); err != nil || len(got) != 0 {
			t.Errorf("missing store = %+v, %v; want empty, nil", got, err)
		}
	})
	t.Run("an undecodable record is an error", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		writeRawFile(t, recordPath(t, town, "gastown", "bad"), "not json")
		if _, err := unreadSeatSubmissions(town); err == nil {
			t.Error("unreadSeatSubmissions = nil error, want one for an undecodable record")
		}
	})
	t.Run("a directory that cannot be listed is an error", func(t *testing.T) {
		t.Parallel()
		for _, tt := range []struct {
			name string
			path func(town string) string
		}{
			{"the store", appliedSeatOutboxDir},
			{"a rig", func(town string) string { return filepath.Join(appliedSeatOutboxDir(town), "gastown") }},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				town := t.TempDir()
				writeRawFile(t, tt.path(town), "not a directory")
				if _, err := unreadSeatSubmissions(town); err == nil {
					t.Errorf("%s that cannot be listed: want an error", tt.name)
				}
			})
		}
	})
}

// recordPath names one seat's applied-outbox record under town.
func recordPath(t *testing.T, town, rig, name string) string {
	t.Helper()
	path, err := appliedSeatOutboxPath(town, rig, name)
	if err != nil {
		t.Fatalf("applied seat outbox path: %v", err)
	}
	return path
}

// writeRawFile writes body at path, making its parent directories.
func writeRawFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("make parent of %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
