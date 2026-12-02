package dashboard

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	eventOldA = `{"id":"a","at":"2026-12-01T11:00:00Z","level":"info","key":"k","title":"old a","text":""}`
	eventNewA = `{"id":"a","at":"2026-12-01T11:30:00Z","level":"info","key":"k","title":"new a","text":""}`
	eventC    = `{"id":"c","at":"2026-12-01T11:20:00Z","level":"warn","key":"k","title":"c","text":""}`
	eventX    = `{"id":"x","at":"2026-12-01T11:00:00Z","level":"info","key":"k","title":"x","text":""}`
	eventY    = `{"id":"y","at":"2026-12-01T12:00:00Z","level":"info","key":"k","title":"y","text":""}`
)

// priorEventLines holds the old a and c lines, a blank line, a line that does
// not parse, a line with no id, and a null line. Only the first and third
// lines survive a fold.
const priorEventLines = eventOldA + "\n" +
	"not json\n" +
	"\n" +
	`{"at":"2026-12-01T11:10:00Z","level":"info","key":"k","title":"no id","text":""}` + "\n" +
	"null\n" +
	eventC + "\n"

func TestFoldEventLines(t *testing.T) {
	t.Parallel()
	at := func(hour, minute int) time.Time { return time.Date(2026, 12, 1, hour, minute, 0, 0, time.UTC) }
	cases := []struct {
		name    string
		data    string
		add     []Alert
		want    string
		wantErr bool
	}{
		{
			name: "new alerts are added oldest first",
			data: "",
			add: []Alert{
				{ID: "y", At: at(12, 0), Level: "info", Key: "k", Title: "y"},
				{ID: "x", At: at(11, 0), Level: "info", Key: "k", Title: "x"},
			},
			want: eventX + "\n" + eventY + "\n",
		},
		{
			name: "a repeated id keeps the added alert when it is newer",
			data: priorEventLines,
			add:  []Alert{{ID: "a", At: at(11, 30), Level: "info", Key: "k", Title: "new a"}},
			want: eventC + "\n" + eventNewA + "\n",
		},
		{
			name: "a repeated id keeps the line when the added alert is older",
			data: priorEventLines,
			add:  []Alert{{ID: "a", At: at(10, 0), Level: "info", Key: "k", Title: "stale a"}},
			want: eventOldA + "\n" + eventC + "\n",
		},
		{
			name: "lines that do not parse, have no id or are blank are dropped",
			data: priorEventLines,
			want: eventOldA + "\n" + eventC + "\n",
		},
		{
			name: "a kept line without a trailing newline gains one",
			data: `{"id":"a","at":"2026-12-01T11:00:00Z","title":"old a"}`,
			want: `{"id":"a","at":"2026-12-01T11:00:00Z","title":"old a"}` + "\n",
		},
		{
			name: "no data and no alerts give no data",
			data: "",
			want: "",
		},
		{
			name:    "an added alert with no id is refused",
			data:    priorEventLines,
			add:     []Alert{{At: at(12, 0), Title: "no id"}},
			wantErr: true,
		},
		{
			name:    "an added alert with a zero time is refused",
			data:    priorEventLines,
			add:     []Alert{{ID: "z", Title: "no time"}},
			wantErr: true,
		},
		{
			name:    "an added alert whose time cannot encode is refused",
			data:    priorEventLines,
			add:     []Alert{{ID: "z", At: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := foldEventLines([]byte(tc.data), tc.add)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("foldEventLines: no error, want one; got %q", got)
				}
				if len(got) != 0 {
					t.Errorf("foldEventLines: returned data with an error: %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("foldEventLines: %v", err)
			}
			if string(got) != tc.want {
				t.Errorf("foldEventLines:\n got %q\nwant %q", got, tc.want)
			}
		})
	}

	t.Run("only the last 100 lines remain", func(t *testing.T) {
		t.Parallel()
		base := at(0, 0)
		var data strings.Builder
		for i := range 100 {
			fmt.Fprintf(&data, `{"id":"n%03d","at":"%s","title":"t"}`+"\n",
				i, base.Add(time.Duration(i)*time.Minute).Format(time.RFC3339))
		}
		newest := Alert{ID: "new", At: base.Add(200 * time.Minute), Title: "new"}
		got, err := foldEventLines([]byte(data.String()), []Alert{newest})
		if err != nil {
			t.Fatalf("foldEventLines: %v", err)
		}
		lines := strings.Split(strings.TrimSuffix(string(got), "\n"), "\n")
		if len(lines) != 100 {
			t.Fatalf("foldEventLines kept %d lines, want 100", len(lines))
		}
		var first, last Alert
		if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
			t.Fatalf("first line does not parse: %v", err)
		}
		if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil {
			t.Fatalf("last line does not parse: %v", err)
		}
		if first.ID != "n001" {
			t.Errorf("first kept line is %s, want n001 (n000 is the oldest and drops)", first.ID)
		}
		if last.ID != "new" {
			t.Errorf("last kept line is %s, want new (the newest added alert)", last.ID)
		}
	})
}
