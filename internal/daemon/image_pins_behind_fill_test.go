package daemon

import (
	"errors"
	"io"
	"log"
	"strings"
	"testing"
	"time"
)

// TestFillImagePinBehindSince: the behind-since read runs for a pin that trails
// its tip and for no other — a pin at its tip has trailed nothing, and a pin
// whose read failed is already unreadable — and the time it answers is the
// trailing pin's BehindSince (gt-wubekc).
func TestFillImagePinBehindSince(t *testing.T) {
	t.Parallel()
	states := []ImagePinState{
		{Name: "bd", Pin: pinsReadBDCommit, Tip: pinsReadBDCommit},
		{Name: "om", Pin: pinsReadOMCommit, Tip: pinsReadOMTip},
		{Name: "hm", Pin: pinsReadHMCommit, Tip: pinsReadHMTip, Err: errors.New("cannot read refs/heads/main")},
	}
	var asked string
	fillImagePinBehindSince(states,
		func(string) string { return pinsReadPinURL("organic-mechanic") },
		func(url, pin, tip string) (time.Time, error) {
			asked = url + " " + pin + " " + tip
			return time.Unix(1700000002, 0), nil
		},
		log.New(io.Discard, "", 0))
	if want := pinsReadPinURL("organic-mechanic") + " " + pinsReadOMCommit + " " + pinsReadOMTip; asked != want {
		t.Errorf("the behind-since read ran for %q, want only the trailing pin as %q", asked, want)
	}
	since := time.Unix(1700000002, 0)
	if !states[0].BehindSince.IsZero() || !states[1].BehindSince.Equal(since) || !states[2].BehindSince.IsZero() {
		t.Errorf("the times = %v, %v, %v; want only the trailing pin's %v", states[0].BehindSince, states[1].BehindSince, states[2].BehindSince, since)
	}
}

// TestFillImagePinBehindSinceFailure: a behind-since read that fails is that
// pin's AgeErr with no BehindSince, leaving Err nil so the commit count still
// counts, and the pin after it still gets its time (gt-wubekc).
func TestFillImagePinBehindSinceFailure(t *testing.T) {
	t.Parallel()
	states := []ImagePinState{
		{Name: "om", Pin: pinsReadOMCommit, Tip: pinsReadOMTip, BehindSince: time.Unix(1600000000, 0)},
		{Name: "bd", Pin: pinsReadBDCommit, Tip: pinsReadBDTip},
	}
	fillImagePinBehindSince(states, pinsReadPinURL,
		func(_ string, pin, _ string) (time.Time, error) {
			if pin == pinsReadOMCommit {
				// A time with the error, so an ignored error cannot pass.
				return time.Unix(1700000002, 0), errors.New("git log: exit status 128")
			}
			return time.Unix(1700000009, 0), nil
		},
		log.New(io.Discard, "", 0))
	if got := states[0]; got.Err != nil || got.AgeErr == nil || !strings.Contains(got.AgeErr.Error(), "exit status 128") || !got.BehindSince.IsZero() {
		t.Errorf("the failed read = %+v, want its AgeErr, no Err and no time", got)
	}
	if got := states[1]; got.Err != nil || got.AgeErr != nil || !got.BehindSince.Equal(time.Unix(1700000009, 0)) {
		t.Errorf("the pin after the failed read = %+v, want its time and no error", got)
	}
}
