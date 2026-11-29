package daemon

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestImageBuildRecordCallsEachRigOnce(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		rigs []string
		want []string
	}{
		{name: "each given rig is collected once, in order", rigs: []string{"alpha", "beta"}, want: []string{"alpha", "beta"}},
		{name: "no rig given collects nothing", rigs: nil, want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got []string
			collect := func(rig string) error {
				got = append(got, rig)
				return nil
			}
			d := &Daemon{}
			if err := d.collectImageBuildRecords(tc.rigs, collect); err != nil {
				t.Fatalf("collectImageBuildRecords = %v, want nil", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("collected %v, want %v", got, tc.want)
			}
		})
	}
}

func TestImageBuildRecordContinuesPastFailure(t *testing.T) {
	t.Parallel()
	errAlpha := errors.New("alpha runs unreadable")
	errGamma := errors.New("gamma registry refused")
	var got []string
	collect := func(rig string) error {
		got = append(got, rig)
		switch rig {
		case "alpha":
			return errAlpha
		case "gamma":
			return errGamma
		}
		return nil
	}
	d := &Daemon{}
	err := d.collectImageBuildRecords([]string{"alpha", "beta", "gamma"}, collect)
	if want := []string{"alpha", "beta", "gamma"}; !slices.Equal(got, want) {
		t.Fatalf("collected %v, want %v: a failed rig must not stop the next", got, want)
	}
	if !errors.Is(err, errAlpha) || !errors.Is(err, errGamma) {
		t.Fatalf("error = %v, want both rig failures joined", err)
	}
	for _, rig := range []string{"alpha", "gamma"} {
		if !strings.Contains(err.Error(), "image rig "+rig+":") {
			t.Fatalf("error = %q, want it to name rig %s", err, rig)
		}
	}
	if strings.Contains(err.Error(), "beta") {
		t.Fatalf("error = %q, want no mention of beta, which succeeded", err)
	}
}

func TestImageBuildRecordRefusesNilCollector(t *testing.T) {
	t.Parallel()
	d := &Daemon{}
	err := d.collectImageBuildRecords([]string{"alpha"}, nil)
	if err == nil || !strings.Contains(err.Error(), "collector") {
		t.Fatalf("collectImageBuildRecords with nil collector = %v, want a refusal naming the collector", err)
	}
}
