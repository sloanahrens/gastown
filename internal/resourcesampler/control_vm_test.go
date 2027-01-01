package resourcesampler

import (
	"io/fs"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fakeControlProc reads /proc paths from files: a name it holds reads as its
// text, and one it leaves out fails like a missing proc file.
func fakeControlProc(files map[string]string) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		body, ok := files[strings.TrimPrefix(path, "/proc/")]
		if !ok {
			return nil, fs.ErrNotExist
		}
		return []byte(body), nil
	}
}

// TestControlVMRow: two calls give the control VM's identity, load and pressure,
// and cpu_pct only on the second, which is measured from the first reading.
func TestControlVMRow(t *testing.T) {
	t.Parallel()
	workspaces := seatWorkspaces(t)
	first := vmSampleTime()
	files := vmProcFilesHealthy()
	firstRow, reading, err := ControlVMRow(fakeControlProc(files), first, nil, workspaces)
	if err != nil {
		t.Fatalf("the first sample: %v", err)
	}
	wantFirst := Row{
		V:                  1,
		TS:                 "2026-11-14T11:00:00Z",
		Source:             "k8s",
		Class:              "node",
		Component:          "vm",
		Name:               "gt-control",
		MemBytes:           (16384000 - 8192000) * 1024,
		Workspace:          "customer-zero",
		Cluster:            seatStringPtr("gt-control"),
		PressureCPUSomePct: seatFloatPtr(1.5),
		PressureMemSomePct: seatFloatPtr(2.25),
		PressureMemFullPct: seatFloatPtr(0.75),
		Load1:              seatFloatPtr(0.52),
	}
	if !reflect.DeepEqual(firstRow, wantFirst) {
		t.Errorf("the first sample's row = %+v, want %+v", firstRow, wantFirst)
	}

	// 1500 busy ticks over 10000 aggregate ticks on four cores is 60 percent of one core.
	files["stat"] = vmStatText(4, 3000, 17000)
	secondRow, _, err := ControlVMRow(fakeControlProc(files), first.Add(time.Minute), &reading, workspaces)
	if err != nil {
		t.Fatalf("the second sample: %v", err)
	}
	wantSecond := wantFirst
	wantSecond.TS = "2026-11-14T11:01:00Z"
	wantSecond.IntervalS = 60
	wantSecond.CPUPct = seatFloatPtr(60)
	if !reflect.DeepEqual(secondRow, wantSecond) {
		t.Errorf("the second sample's row = %+v, want %+v", secondRow, wantSecond)
	}
}

// TestControlVMRowMissingFiles: an unreadable pressure/cpu leaves its field
// null and keeps the row; an unreadable stat or meminfo, or a nil workspace map,
// is refused with the control VM's prefix.
func TestControlVMRowMissingFiles(t *testing.T) {
	t.Parallel()
	workspaces := seatWorkspaces(t)
	files := vmProcFilesHealthy()
	delete(files, "pressure/cpu")
	row, _, err := ControlVMRow(fakeControlProc(files), vmSampleTime(), nil, workspaces)
	if err != nil || row.PressureCPUSomePct != nil {
		t.Errorf("no cpu pressure file: cpu pressure = %s, err = %v; want null and no error", floatText(row.PressureCPUSomePct), err)
	}

	for _, test := range []struct {
		name, gone string
		noMap      bool
	}{
		{"an unreadable stat", "stat", false},
		{"an unreadable meminfo", "meminfo", false},
		{"no workspace map", "", true},
	} {
		files := vmProcFilesHealthy()
		delete(files, test.gone)
		ws := workspaces
		if test.noMap {
			ws = nil
		}
		if _, _, err := ControlVMRow(fakeControlProc(files), vmSampleTime(), nil, ws); err == nil || !strings.HasPrefix(err.Error(), "control vm: ") {
			t.Errorf("%s: err = %v, want an error starting %q", test.name, err, "control vm: ")
		}
	}
}
