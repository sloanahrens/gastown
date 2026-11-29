package daemon

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/reconcile"
)

// TestReconcilerStartableFilters: a parked duty and an unrecorded one are
// dropped and a running one stays, in input order.
func TestReconcilerStartableFilters(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	obs := []reconcile.Observation{
		{Duty: "backup", Verdict: reconcile.VerdictOK},
		{Duty: "gc:gt", Verdict: reconcile.VerdictOK},
		{Duty: "doctor", Verdict: reconcile.VerdictOK},
		{Duty: "witness", Verdict: reconcile.VerdictOK},
	}
	if err := WriteDutyState(root, at, obs, nil); err != nil {
		t.Fatalf("seed the duty record: %v", err)
	}
	if err := ParkDuty(root, "backup", at, "cycle failed"); err != nil {
		t.Fatalf("park backup: %v", err)
	}
	d := &Daemon{config: &Config{TownRoot: root}}
	d.rememberUnrecorded([]string{"gc:gt"})
	for _, tc := range []struct{ input, want []string }{
		{[]string{"backup", "doctor"}, []string{"doctor"}},
		{[]string{"gc:gt", "doctor"}, []string{"doctor"}},
		{[]string{"witness", "doctor"}, []string{"witness", "doctor"}},
	} {
		got, err := d.reconcilerStartable(tc.input)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("reconcilerStartable(%v) = %v, %v; want %v", tc.input, got, err, tc.want)
		}
	}
}

// TestReconcilerStartableUnreadable: an unreadable duty record answers no
// duties and the error.
func TestReconcilerStartableUnreadable(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := dutyStatePath(root)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := (&Daemon{config: &Config{TownRoot: root}}).reconcilerStartable([]string{"backup"})
	if err == nil || errors.Is(err, fs.ErrNotExist) || len(got) != 0 {
		t.Fatalf("reconcilerStartable = %v, %v; want no duties and an error that is not absence", got, err)
	}
}
