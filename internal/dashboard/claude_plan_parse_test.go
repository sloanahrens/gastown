package dashboard

import (
	"bufio"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

// ParseClaudePlanSeries decodes the sample lines of any reader: a line that will
// not parse or carries no instant is skipped, and a read that fails, or meets a
// line over the cap, ends with its error and no samples.
func TestParseClaudePlanSeries(t *testing.T) {
	t.Parallel()

	resets := planDate(2026, time.October, 19).Unix()
	first := planDate(2026, time.October, 3)
	last := planDate(2026, time.October, 4)
	readErr := errors.New("the reader failed")
	rows := []struct {
		name    string
		body    io.Reader
		want    []ClaudePlanSample
		wantErr error
	}{
		{
			name: "good lines are returned in order",
			body: strings.NewReader(planLine(first, 0, 30, resets) + "\n" + planLine(last, 0, 31, resets) + "\n"),
			want: []ClaudePlanSample{planSample(first, 30, resets), planSample(last, 31, resets)},
		},
		{
			name: "a line that will not parse is skipped",
			body: strings.NewReader(planLine(first, 0, 30, resets) + "\n" + `{"t":` + "\n" + planLine(last, 0, 31, resets) + "\n"),
			want: []ClaudePlanSample{planSample(first, 30, resets), planSample(last, 31, resets)},
		},
		{
			name: "a line with no instant is skipped",
			body: strings.NewReader(planLine(first, 0, 30, resets) + "\n" + `{"seven_day":5}` + "\n" + planLine(last, 0, 31, resets) + "\n"),
			want: []ClaudePlanSample{planSample(first, 30, resets), planSample(last, 31, resets)},
		},
		{
			name:    "a reader that fails returns its error",
			body:    iotest.ErrReader(readErr),
			wantErr: readErr,
		},
		{
			name:    "a line over the cap ends the read with the scanner's error",
			body:    strings.NewReader(strings.Repeat("x", claudePlanMaxLineBytes+1) + "\n"),
			wantErr: bufio.ErrTooLong,
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()

			got, err := ParseClaudePlanSeries(row.body)
			if !errors.Is(err, row.wantErr) {
				t.Fatalf("the error is %v, want %v", err, row.wantErr)
			}
			if !reflect.DeepEqual(got, row.want) {
				t.Errorf("the read gave %+v, want %+v", got, row.want)
			}
		})
	}
}
