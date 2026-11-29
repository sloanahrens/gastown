package daemon

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// TestPlanImagePinsFilesAPinTrailingTooLong drives the trailing clock: a pin
// three commits behind a tip minutes newer files once its oldest trailed commit
// is imagePinsFileAge before now, and not one second sooner (gt-4bsghy).
func TestPlanImagePinsFilesAPinTrailingTooLong(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	// Behind stays far under imagePinsFileBehind and Age far under
	// imagePinsFileAge, so only the trailing clock can file this pin.
	pin := func(trailed time.Duration) ImagePinState {
		return ImagePinState{Name: "hm", Pin: "pin-hm", Tip: "tip-hm", Behind: 3, Age: time.Minute, BehindSince: now.Add(-trailed)}
	}

	tests := []struct {
		name    string
		trailed time.Duration
		want    bool
	}{
		{"exactly the file age files", imagePinsFileAge, true},
		{"one second short files nothing", imagePinsFileAge - time.Second, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := PlanImagePins([]ImagePinState{pin(tt.trailed)}, nil, now)
			if filed := len(got.File) == 1; filed != tt.want {
				t.Errorf("a pin trailing for %s: filed = %v, want %v (File %+v)", tt.trailed, filed, tt.want, got.File)
			}
		})
	}
}

// TestPlanImagePinsTrailingRuleRefusals: a pin that has trailed for longer than
// the file age still files nothing when its behind-since was not read, when its
// read failed, or while a refresh bead is open (gt-4bsghy).
func TestPlanImagePinsTrailingRuleRefusals(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	trailing := ImagePinState{Name: "hm", Pin: "pin-hm", Tip: "tip-hm", Behind: 3, Age: time.Minute, BehindSince: now.Add(-imagePinsFileAge - time.Hour)}
	unread := trailing
	unread.BehindSince = time.Time{}
	failed := trailing
	failed.Err = errors.New("ls-remote exited 128")

	tests := []struct {
		name string
		pin  ImagePinState
		open *ImagePinRefreshBead
	}{
		{"a zero behind-since was not read", unread, nil},
		{"a pin whose read failed", failed, nil},
		{"an open refresh bead blocks a second", trailing, &ImagePinRefreshBead{ID: "gt-refresh7", OpenedAt: now.Add(-time.Hour)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := PlanImagePins([]ImagePinState{tt.pin}, tt.open, now)
			if len(got.File) != 0 {
				t.Errorf("File = %+v, want nothing filed", got.File)
			}
		})
	}
}

// TestImagePinsRefreshSaysDaysTrailing: the line for a pin filed by the
// trailing clock says how many whole days it has trailed its source, truncated
// rather than rounded (gt-4bsghy).
func TestImagePinsRefreshSaysDaysTrailing(t *testing.T) {
	t.Parallel()
	pin := refreshPin("hm", pinHM, tipHM, 3)
	pin.Age = time.Minute
	// Five and a half days: five whole days have passed, so a rounded count
	// prints six and fails.
	pin.BehindSince = refreshFiledAt.Add(-imagePinsFileAge - 12*time.Hour)

	draft, err := imagePinsRefreshBead([]ImagePinState{pin}, refreshFiledAt)
	if err != nil {
		t.Fatalf("imagePinsRefreshBead: %v", err)
	}
	line := goalPinLine(draft.Description, "hm")
	if want := "3 commits behind, and it has trailed its source's origin/main for 5 days"; !strings.Contains(line, want) {
		t.Errorf("hm line does not carry %q:\n%s", want, line)
	}
}
