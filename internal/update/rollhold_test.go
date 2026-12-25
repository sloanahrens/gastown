package update

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRollHoldRecord holds that the roll hold round-trips through
// roll-hold.json, is exclusive, refuses bad records, fails closed on a damaged
// file, and answers absent without an error.
func TestRollHoldRecord(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	want := RollHold{
		Reason: "deployer sitting",
		Owner:  "operator",
		Since:  time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC),
	}

	if got, ok, err := ReadRollHold(town); err != nil || ok {
		t.Fatalf("ReadRollHold absent = (%+v, %v, %v), want (RollHold{}, false, nil)", got, ok, err)
	}
	if ok, err := RemoveRollHold(town); err != nil || ok {
		t.Fatalf("RemoveRollHold of none = (%v, %v), want (false, nil)", ok, err)
	}

	if err := WriteRollHold(town, want); err != nil {
		t.Fatalf("WriteRollHold: %v", err)
	}
	if _, err := os.Stat(filepath.Join(Dir(town), rollHoldFileName)); err != nil {
		t.Errorf("%s is not in the update state directory: %v", rollHoldFileName, err)
	}
	got, ok, err := ReadRollHold(town)
	if err != nil || !ok {
		t.Fatalf("ReadRollHold = (%+v, %v, %v), want the record present", got, ok, err)
	}
	if got.Reason != want.Reason || got.Owner != want.Owner || !got.Since.Equal(want.Since) {
		t.Errorf("ReadRollHold = %+v, want %+v", got, want)
	}

	if err := WriteRollHold(town, RollHold{Reason: "second", Owner: "other", Since: want.Since}); err == nil {
		t.Error("a second WriteRollHold returned nil, want a refusal")
	}
	if got, _, err := ReadRollHold(town); err != nil || got.Reason != want.Reason {
		t.Errorf("a refused write changed the hold: (%+v, %v)", got, err)
	}

	for _, bad := range []RollHold{
		{Reason: "", Owner: "operator", Since: want.Since},
		{Reason: "deployer sitting", Owner: "", Since: want.Since},
		{Reason: "unencodable", Owner: "operator", Since: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		if err := WriteRollHold(t.TempDir(), bad); err == nil {
			t.Errorf("WriteRollHold(%+v) returned nil, want a refusal", bad)
		}
	}

	garbled := t.TempDir()
	if err := os.MkdirAll(Dir(garbled), dirMode); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(Dir(garbled), rollHoldFileName), []byte("{not json"), fileMode); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadRollHold(garbled); err == nil {
		t.Error("ReadRollHold of a garbled file returned nil error, want a read error")
	}

	unreadable := t.TempDir()
	if err := os.MkdirAll(filepath.Join(Dir(unreadable), rollHoldFileName, "child"), dirMode); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadRollHold(unreadable); err == nil {
		t.Error("ReadRollHold of an unreadable file returned nil error, want a read error")
	}

	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), fileMode); err != nil {
		t.Fatal(err)
	}
	if err := WriteRollHold(blocker, want); err == nil {
		t.Error("WriteRollHold under a file returned nil error, want a directory error")
	}

	if _, err := RemoveRollHold(unreadable); err == nil {
		t.Error("RemoveRollHold of a non-empty directory returned nil error, want a removal error")
	}
	if ok, err := RemoveRollHold(town); err != nil || !ok {
		t.Fatalf("RemoveRollHold = (%v, %v), want (true, nil)", ok, err)
	}
	if _, ok, err := ReadRollHold(town); err != nil || ok {
		t.Errorf("ReadRollHold after Remove = (_, %v, %v), want (false, nil)", ok, err)
	}
}

// failFile lets a test drive the Write and Close failure branches of
// writeRollHoldFile over a real file.
type failFile struct {
	*os.File
	writeErr error
	closeErr error
}

func (f failFile) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.File.Write(p)
}

func (f failFile) Close() error {
	if err := f.File.Close(); err != nil {
		return err
	}
	return f.closeErr
}

// TestRollHoldWriteFailureRemovesTheFile holds that a failed Write or Close
// returns the error and leaves no roll hold file behind.
func TestRollHoldWriteFailureRemovesTheFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		writeErr error
		closeErr error
	}{
		{name: "Write fails", writeErr: errors.New("write failed")},
		{name: "Close fails", closeErr: errors.New("close failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), rollHoldFileName)
			create := func(p string) (io.WriteCloser, error) {
				f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
				if err != nil {
					return nil, err
				}
				return failFile{File: f, writeErr: tc.writeErr, closeErr: tc.closeErr}, nil
			}
			err := writeRollHoldFile(path, []byte(`{"reason":"r","owner":"o"}`), create)
			want := tc.writeErr
			if want == nil {
				want = tc.closeErr
			}
			if !errors.Is(err, want) {
				t.Fatalf("writeRollHoldFile = %v, want error wrapping %v", err, want)
			}
			if _, serr := os.Stat(path); !errors.Is(serr, os.ErrNotExist) {
				t.Errorf("Stat(%s) = %v, want the file removed", path, serr)
			}
		})
	}
}

// TestRollHoldReadRefusesABlankRecord holds that a file with a blank or missing
// reason or owner is a read error naming the path, never a hold or absent.
func TestRollHoldReadRefusesABlankRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "blank reason", body: `{"reason":"   ","owner":"operator"}`},
		{name: "missing reason", body: `{"owner":"operator"}`},
		{name: "blank owner", body: `{"reason":"deployer sitting","owner":"  "}`},
		{name: "missing owner", body: `{"reason":"deployer sitting"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if err := os.MkdirAll(Dir(town), dirMode); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(Dir(town), rollHoldFileName)
			if err := os.WriteFile(path, []byte(tc.body), fileMode); err != nil {
				t.Fatal(err)
			}
			got, ok, err := ReadRollHold(town)
			if err == nil {
				t.Fatalf("ReadRollHold(%s) = (%+v, %v, nil), want an error", tc.body, got, ok)
			}
			if ok {
				t.Errorf("ReadRollHold(%s) = (_, true, %v), want present false", tc.body, err)
			}
			if !strings.Contains(err.Error(), path) {
				t.Errorf("ReadRollHold error %q does not name the path %s", err, path)
			}
		})
	}
}
