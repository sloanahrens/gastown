package doltpause

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)

func writeMarker(t *testing.T, until time.Time) string {
	t.Helper()
	town := t.TempDir()
	if err := Write(town, Marker{Actor: "deacon", Reason: "weekly gc", Until: until, Since: t0}); err != nil {
		t.Fatal(err)
	}
	return town
}

func TestCurrent_ActiveMarker(t *testing.T) {
	t.Parallel()
	town := writeMarker(t, t0.Add(time.Hour))
	m := Current(town, t0)
	if m == nil {
		t.Fatal("Current = nil, want the marker")
	}
	if m.Actor != "deacon" || m.Reason != "weekly gc" || !m.Until.Equal(t0.Add(time.Hour)) {
		t.Errorf("marker = %+v", m)
	}
	if !strings.HasPrefix(m.Message(), "Dolt paused by deacon until ") || !strings.HasSuffix(m.Message(), ": weekly gc") {
		t.Errorf("Message = %q", m.Message())
	}
}

func TestCurrent_LapsedMarkerIsAbsent(t *testing.T) {
	t.Parallel()
	town := writeMarker(t, t0.Add(time.Minute))
	if m := Current(town, t0.Add(time.Minute)); m != nil {
		t.Errorf("Current at until = %+v, want nil", m)
	}
}

func TestCurrent_MissingAndMalformed(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if m := Current(town, t0); m != nil {
		t.Errorf("no marker: Current = %+v", m)
	}
	if m := Current("", t0); m != nil {
		t.Errorf("empty town: Current = %+v", m)
	}
	if err := os.MkdirAll(town+"/daemon", 0o755); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"not json", `{"actor":"x","reason":"y"}`} {
		if err := os.WriteFile(Path(town), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if m := Current(town, t0); m != nil {
			t.Errorf("%q: Current = %+v, want nil", body, m)
		}
		if _, err := Read(town); err == nil {
			t.Errorf("%q: Read err = nil, want parse error", body)
		}
	}
}

func TestWrite_RequiresFields(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	for _, m := range []Marker{
		{Reason: "r", Until: t0},
		{Actor: "a", Until: t0},
		{Actor: "a", Reason: "r"},
	} {
		if err := Write(town, m); err == nil {
			t.Errorf("Write(%+v) = nil, want error", m)
		}
	}
}

func TestClaim_HeldByOtherActorKeepsFile(t *testing.T) {
	t.Parallel()
	town := writeMarker(t, t0.Add(time.Hour))
	before, err := os.ReadFile(Path(town))
	if err != nil {
		t.Fatal(err)
	}
	held, err := Read(town)
	if err != nil {
		t.Fatal(err)
	}
	err = Claim(town, Marker{Actor: "backup", Reason: "nightly", Until: t0.Add(time.Hour)}, t0)
	if !errors.Is(err, ErrHeld) || err.Error() != held.Message() {
		t.Errorf("Claim = %v, want ErrHeld reading %q", err, held.Message())
	}
	after, err := os.ReadFile(Path(town))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("marker changed:\n%s\nwant:\n%s", after, before)
	}
}

func TestClaim_ReplacesUnheld(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		held *Marker
	}{
		{"missing", nil},
		{"lapsed other actor", &Marker{Actor: "deacon", Reason: "weekly gc", Until: t0.Add(-time.Minute)}},
		{"live same actor", &Marker{Actor: "backup", Reason: "old run", Until: t0.Add(time.Hour)}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if c.held != nil {
				if err := Write(town, *c.held); err != nil {
					t.Fatal(err)
				}
			}
			want := Marker{Actor: "backup", Reason: "nightly", Until: t0.Add(time.Hour)}
			if err := Claim(town, want, t0); err != nil {
				t.Fatalf("Claim = %v, want nil", err)
			}
			got, err := Read(town)
			if err != nil {
				t.Fatal(err)
			}
			if got.Actor != want.Actor || !got.Until.Equal(want.Until) {
				t.Errorf("marker = %+v, want actor %q until %s", got, want.Actor, want.Until)
			}
		})
	}
}

func TestRemove(t *testing.T) {
	t.Parallel()
	town := writeMarker(t, t0.Add(time.Hour))
	if had, err := Remove(town); !had || err != nil {
		t.Fatalf("Remove = %v, %v; want true, nil", had, err)
	}
	if had, err := Remove(town); had || err != nil {
		t.Fatalf("second Remove = %v, %v; want false, nil", had, err)
	}
}

func TestRemoveOwned(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		marker   Marker // written when Actor is set
		raw      string // overwrites the marker when set
		wantHad  bool
		wantErr  bool
		wantFile bool // the marker stays on disk, unchanged
	}{
		{name: "owned marker is removed", marker: Marker{Actor: "gc", Reason: "backup", Until: t0.Add(time.Hour)}, wantHad: true},
		{name: "other actor's marker is kept", marker: Marker{Actor: "mayor", Reason: "pause", Until: t0.Add(time.Hour)}, wantFile: true},
		{name: "missing marker"},
		{name: "unparseable marker is kept", marker: Marker{Actor: "gc", Reason: "backup", Until: t0.Add(time.Hour)}, raw: "not json", wantErr: true, wantFile: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if c.marker.Actor != "" {
				if err := Write(town, c.marker); err != nil {
					t.Fatal(err)
				}
			}
			if c.raw != "" {
				if err := os.WriteFile(Path(town), []byte(c.raw), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := os.ReadFile(Path(town))
			had, err := RemoveOwned(town, "gc")
			if had != c.wantHad || (err != nil) != c.wantErr || c.wantErr && !strings.Contains(err.Error(), Path(town)) {
				t.Fatalf("RemoveOwned = %v, %v; want %v, wantErr %v naming %s", had, err, c.wantHad, c.wantErr, Path(town))
			}
			after, err := os.ReadFile(Path(town))
			if kept := err == nil; kept != c.wantFile || kept && !bytes.Equal(before, after) {
				t.Errorf("marker kept = %v, want %v; bytes %q became %q", kept, c.wantFile, before, after)
			}
		})
	}
}

func TestExplain(t *testing.T) {
	t.Parallel()
	cause := errors.New("connection refused")
	town := writeMarker(t, t0.Add(time.Hour))

	err := Explain(town, t0, cause)
	var pe *Error
	if !errors.As(err, &pe) || !errors.Is(err, cause) {
		t.Fatalf("Explain = %v, want *Error wrapping cause", err)
	}
	if !strings.HasPrefix(err.Error(), "Dolt paused by deacon") {
		t.Errorf("Error() = %q", err.Error())
	}
	if again := Explain(town, t0, err); again != err {
		t.Errorf("Explain re-wrapped an *Error")
	}
	if got := Explain(town, t0.Add(2*time.Hour), cause); got != cause {
		t.Errorf("lapsed: Explain = %v, want cause unchanged", got)
	}
	if got := Explain(town, t0, nil); got != nil {
		t.Errorf("nil err: Explain = %v", got)
	}
}

func TestStale(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		m     Marker
		stale bool
	}{
		{"fresh", Marker{Since: t0, Until: t0.Add(time.Hour)}, false},
		{"lapsed", Marker{Since: t0.Add(-2 * time.Hour), Until: t0.Add(-time.Hour)}, true},
		{"old", Marker{Since: t0.Add(-25 * time.Hour), Until: t0.Add(time.Hour)}, true},
		{"far until", Marker{Since: t0, Until: t0.Add(48 * time.Hour)}, true},
	}
	for _, c := range cases {
		if got := c.m.Stale(t0) != ""; got != c.stale {
			t.Errorf("%s: Stale = %q, want stale=%v", c.name, c.m.Stale(t0), c.stale)
		}
	}
}
