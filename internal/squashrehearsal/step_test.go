package squashrehearsal

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestSquashRehearseStep: the step record keeps name, start, milliseconds, result and error, even when the write fails.
func TestSquashRehearseStep(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	stepErr, writeErr := errors.New("step failed"), errors.New("disk full")
	cases := []struct {
		name     string
		result   any
		doErr    error
		writeErr error
		wantErr  []string
		recErr   string
	}{
		{name: "success", result: "ok"},
		{name: "step error", result: "partial", doErr: stepErr, wantErr: []string{"step failed"}, recErr: "step failed"},
		{name: "write error", result: "ok", writeErr: writeErr, wantErr: []string{"disk full"}},
		{name: "both", result: "partial", doErr: stepErr, writeErr: writeErr, wantErr: []string{"step failed", "disk full"}, recErr: "step failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			times := []time.Time{start, start.Add(1500 * time.Millisecond)}
			now := func() time.Time { t := times[0]; times = times[1:]; return t }
			var kind string
			var data any
			write := func(k string, d any) error { kind, data = k, d; return tc.writeErr }
			err := RunStep(t.Context(), Step{Name: "squash", Do: func(context.Context) (any, error) { return tc.result, tc.doErr }}, now, write)
			if tc.wantErr == nil && err != nil {
				t.Fatalf("RunStep() = %v, want nil", err)
			}
			for _, want := range tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("RunStep() = %v, want error containing %q", err, want)
				}
			}
			rec, ok := data.(stepRecord)
			if !ok || kind != "step" {
				t.Fatalf("write(%q, %T), want (\"step\", stepRecord)", kind, data)
			}
			if rec.Name != "squash" || rec.Started != start.Format(time.RFC3339Nano) || rec.Millis != 1500 || rec.Result != tc.result || rec.Error != tc.recErr {
				t.Fatalf("record = %+v, want squash, %s, 1500 ms, %v, %q", rec, start.Format(time.RFC3339Nano), tc.result, tc.recErr)
			}
		})
	}
}
