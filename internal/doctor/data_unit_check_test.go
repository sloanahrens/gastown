package doctor

import (
	"errors"
	"strings"
	"testing"
)

// healthyPs is the compose ps output of a unit whose Dolt service runs healthy.
const healthyPs = "dolt running healthy\n"

// dataUnitFixture is one data unit as the rung reads it. ps is the compose ps
// output; psErr makes the status call fail.
type dataUnitFixture struct {
	ps    string
	psErr bool
}

// healthyDataUnit is a unit whose rung passes.
func healthyDataUnit() dataUnitFixture {
	return dataUnitFixture{ps: healthyPs}
}

// dataUnitCalls counts the calls one check makes to the compose status, so a test
// can say the status was or was not read.
type dataUnitCalls struct {
	ps int
}

// newDataUnitCheck builds the check over fx, named on the command line. The status
// call answers from the fixture.
func newDataUnitCheck(fx dataUnitFixture) *DataUnitCheck {
	return NewDataUnitCheck(true, func(string) ([]byte, error) {
		if fx.psErr {
			return nil, errors.New("docker compose ps for gt-data: docker exited with status 1")
		}
		return []byte(fx.ps), nil
	})
}

func TestDataUnitDoctor(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		fx          func() dataUnitFixture
		wantStatus  CheckStatus
		wantRung    string // the rung the message names; empty for OK
		wantDetails int    // rungs passed, listed in Details
	}{
		{
			name:        "every rung passes",
			fx:          healthyDataUnit,
			wantStatus:  StatusOK,
			wantDetails: 1,
		},
		{
			name: "dolt is not running",
			fx: func() dataUnitFixture {
				fx := healthyDataUnit()
				fx.ps = "dolt exited\n"
				return fx
			},
			wantStatus: StatusError,
			wantRung:   "dolt",
		},
		{
			name: "dolt is running but not healthy",
			fx: func() dataUnitFixture {
				fx := healthyDataUnit()
				fx.ps = "dolt running starting\n"
				return fx
			},
			wantStatus: StatusError,
			wantRung:   "dolt",
		},
		{
			name: "dolt has no health check, so it is not healthy",
			fx: func() dataUnitFixture {
				fx := healthyDataUnit()
				fx.ps = "dolt running\n"
				return fx
			},
			wantStatus: StatusError,
			wantRung:   "dolt",
		},
		{
			name: "dolt is not in the unit",
			fx: func() dataUnitFixture {
				fx := healthyDataUnit()
				fx.ps = ""
				return fx
			},
			wantStatus: StatusError,
			wantRung:   "dolt",
		},
		{
			name: "dolt is listed twice",
			fx: func() dataUnitFixture {
				fx := healthyDataUnit()
				fx.ps = "dolt running healthy\ndolt running healthy\n"
				return fx
			},
			wantStatus: StatusError,
			wantRung:   "dolt",
		},
		{
			name: "the compose status cannot be read",
			fx: func() dataUnitFixture {
				fx := healthyDataUnit()
				fx.psErr = true
				return fx
			},
			wantStatus: StatusError,
			wantRung:   "unit",
		},
		{
			name: "dolt's ps line names no state",
			fx: func() dataUnitFixture {
				fx := healthyDataUnit()
				fx.ps = "dolt\n"
				return fx
			},
			wantStatus: StatusError,
			wantRung:   "dolt",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newDataUnitCheck(tt.fx())
			res := c.Run(&CheckContext{TownRoot: t.TempDir()})
			if res.Status != tt.wantStatus {
				t.Fatalf("status = %v, want %v; message %q", res.Status, tt.wantStatus, res.Message)
			}
			if tt.wantRung != "" && !strings.Contains(res.Message, "data unit rung "+tt.wantRung+" failed") {
				t.Errorf("message %q does not name the first failing rung %q", res.Message, tt.wantRung)
			}
			if tt.wantRung == "" && len(res.Details) != tt.wantDetails {
				t.Errorf("details = %v, want %d rungs passed", res.Details, tt.wantDetails)
			}
		})
	}
}

func TestDataUnitDoctorSkipped(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		named      bool
		ps         bool // whether the status reader is wired
		wantStatus CheckStatus
		wantText   string
		wantPs     int // status reads the check makes
	}{
		{
			name:       "not named by --check is skipped with the reason",
			named:      false,
			ps:         true,
			wantStatus: StatusSkipped,
			wantText:   "not selected: name it with --check data-unit",
		},
		{
			name:       "not named and unwired is still skipped, never failed",
			named:      false,
			ps:         false,
			wantStatus: StatusSkipped,
			wantText:   "not selected: name it with --check data-unit",
		},
		{
			name:       "named with the status reader unwired is refused, not skipped",
			named:      true,
			ps:         false,
			wantStatus: StatusError,
			wantText:   "not wired",
		},
		{
			name:       "named with Dolt alone healthy passes",
			named:      true,
			ps:         true,
			wantStatus: StatusOK,
			wantText:   "Dolt is up",
			wantPs:     1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := &dataUnitCalls{}
			var ps func(string) ([]byte, error)
			if tt.ps {
				ps = func(string) ([]byte, error) {
					calls.ps++
					return []byte(healthyPs), nil
				}
			}
			c := NewDataUnitCheck(tt.named, ps)
			res := c.Run(&CheckContext{TownRoot: t.TempDir()})
			if res.Status != tt.wantStatus {
				t.Fatalf("status = %v, want %v; message %q", res.Status, tt.wantStatus, res.Message)
			}
			if !strings.Contains(res.Message, tt.wantText) {
				t.Errorf("message %q does not say %q", res.Message, tt.wantText)
			}
			if calls.ps != tt.wantPs {
				t.Errorf("status reads = %d, want %d: a check that does not run must read nothing", calls.ps, tt.wantPs)
			}
		})
	}
}

// The check's status reader gets the town root it was run for, and an error from
// it fails the unit rung, with the error's text in the message.
func TestDataUnitDoctorReadsTheRunTown(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	var got string
	c := NewDataUnitCheck(true, func(townRoot string) ([]byte, error) {
		got = townRoot
		return nil, errors.New("docker compose ps for gt-data: docker exited with status 1")
	})
	res := c.Run(&CheckContext{TownRoot: town})
	if got != town {
		t.Errorf("status reader got town %q, want %q", got, town)
	}
	if res.Status != StatusError || !strings.Contains(res.Message, "data unit rung unit failed") {
		t.Errorf("status = %v, message %q; want the unit rung to fail", res.Status, res.Message)
	}
}
