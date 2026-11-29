package daemon

import (
	"bytes"
	"errors"
	"log"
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
			d.collectImageBuildRecords(tc.rigs, collect)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("collected %v, want %v", got, tc.want)
			}
		})
	}
}

func TestImageBuildRecordLogsEachRigFailureOnce(t *testing.T) {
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
	var logs bytes.Buffer
	d := &Daemon{logger: log.New(&logs, "", 0)}
	d.collectImageBuildRecords([]string{"alpha", "beta", "gamma"}, collect)
	if want := []string{"alpha", "beta", "gamma"}; !slices.Equal(got, want) {
		t.Fatalf("collected %v, want %v: a failed rig must not stop the next", got, want)
	}
	lines := strings.Split(strings.TrimSuffix(logs.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("logged %d lines %q, want one line per failed rig", len(lines), logs.String())
	}
	if want := "image build records: image rig alpha: alpha runs unreadable"; lines[0] != want {
		t.Fatalf("first line = %q, want %q", lines[0], want)
	}
	if want := "image build records: image rig gamma: gamma registry refused"; lines[1] != want {
		t.Fatalf("second line = %q, want %q", lines[1], want)
	}
	if strings.Contains(logs.String(), "beta") {
		t.Fatalf("logged %q, want no mention of beta, which succeeded", logs.String())
	}
}

func TestImageBuildRecordLogsNilCollectorAndRunsNoRig(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	d := &Daemon{logger: log.New(&logs, "", 0)}
	d.collectImageBuildRecords([]string{"alpha"}, nil)
	lines := strings.Split(strings.TrimSuffix(logs.String(), "\n"), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "no collector") {
		t.Fatalf("logged %q, want one line saying there is no collector", logs.String())
	}
}
