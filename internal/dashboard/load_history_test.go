package dashboard

import (
	"math"
	"testing"
	"time"
)

// priorLoadHistory has a line one second older than the window, a line exactly
// on the window's edge, a line that does not parse, a blank line, a line whose
// load is not a number and two recent lines.
const priorLoadHistory = `{"at":"2026-11-30T11:59:59Z","load":0.2}
{"at":"2026-11-30T12:00:00Z","load":0.4}
not json

{"at":"2026-12-01T11:00:00Z","load":"high"}
{"at":"2026-12-01T11:30:00Z","load":0.7}
`

func TestFoldLoadHistory(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	const sample = `{"at":"2026-12-01T12:00:00Z","load":1.5}` + "\n"
	cases := []struct {
		name    string
		data    string
		at      time.Time
		load    float64
		want    string
		wantErr bool
	}{
		{
			name: "lines older than 24 hours and lines that do not parse are dropped, and the sample is last",
			data: priorLoadHistory,
			at:   at,
			load: 1.5,
			want: `{"at":"2026-11-30T12:00:00Z","load":0.4}
{"at":"2026-12-01T11:30:00Z","load":0.7}
` + sample,
		},
		{
			name: "a line exactly 24 hours old is kept",
			data: `{"at":"2026-11-30T12:00:00Z","load":0.4}` + "\n",
			at:   at,
			load: 1.5,
			want: `{"at":"2026-11-30T12:00:00Z","load":0.4}` + "\n" + sample,
		},
		{
			name: "a line kept without a trailing newline gains one",
			data: `{"at":"2026-12-01T11:30:00Z","load":0.7}`,
			at:   at,
			load: 1.5,
			want: `{"at":"2026-12-01T11:30:00Z","load":0.7}` + "\n" + sample,
		},
		{
			name: "a history of only old lines keeps the sample alone",
			data: `{"at":"2026-11-29T00:00:00Z","load":0.1}` + "\n",
			at:   at,
			load: 1.5,
			want: sample,
		},
		{
			name: "empty data gives the new line alone",
			data: "",
			at:   at,
			load: 1.5,
			want: sample,
		},
		{
			name:    "zero instant is refused",
			data:    priorLoadHistory,
			at:      time.Time{},
			load:    1.5,
			wantErr: true,
		},
		{
			name:    "NaN load is refused, since it does not encode",
			data:    priorLoadHistory,
			at:      at,
			load:    math.NaN(),
			wantErr: true,
		},
		{
			name:    "instant outside years 0 to 9999 is refused, since it does not encode",
			data:    priorLoadHistory,
			at:      time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC),
			load:    1.5,
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := foldLoadHistory([]byte(tc.data), tc.at, tc.load)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("foldLoadHistory returned %q and no error; want a refusal", got)
				}
				if got != nil {
					t.Fatalf("foldLoadHistory returned %q with its error; want no data", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("foldLoadHistory: %v", err)
			}
			if string(got) != tc.want {
				t.Fatalf("foldLoadHistory =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}
