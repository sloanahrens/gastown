package cmd

import (
	"errors"
	"strings"
	"testing"
)

func entryProfiledCfgRefuses(t *testing.T, patrolErr error) error {
	t.Helper()
	r := townRig()
	r.patrolErr = patrolErr
	e := r.entrypoint()
	e.rehearsal = true
	err := runContainerEntrypoint(e)
	if err == nil {
		t.Fatal("started with no usable patrol config; want a refusal")
	}
	if len(r.calls) != 0 {
		t.Errorf("ran %v; want nothing", r.calls)
	}
	return err
}

func TestEntryProfiledCfgRefusesNoConfig(t *testing.T) {
	t.Parallel()
	err := entryProfiledCfgRefuses(t, nil)
	if !strings.Contains(err.Error(), "no patrol config") || !strings.Contains(err.Error(), "nothing was started") {
		t.Errorf("err = %v, want no patrol config and nothing was started", err)
	}
}

func TestEntryProfiledCfgRefusesReadFailure(t *testing.T) {
	t.Parallel()
	readErr := errors.New("permission denied")
	err := entryProfiledCfgRefuses(t, readErr)
	if !errors.Is(err, readErr) {
		t.Errorf("err = %v, want it to wrap %v", err, readErr)
	}
}
