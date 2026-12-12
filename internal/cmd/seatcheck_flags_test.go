package cmd

import (
	"strings"
	"testing"
	"time"
)

func TestParseSeatCheckTimes(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	ok, later := at.Format(time.RFC3339), at.Add(time.Hour).Format(time.RFC3339)
	for _, c := range []struct{ name, since, switchAt, want string }{
		{"both valid", ok, later, ""},
		{"empty since", "", ok, "--since"},
		{"empty switch", ok, "", "--switch"},
		{"unparsable since", "soon", ok, "--since"},
		{"unparsable switch", ok, "soon", "--switch"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			since, switchAt, err := parseSeatCheckTimes(c.since, c.switchAt)
			if c.want == "" {
				if err != nil || !since.Equal(at) || !switchAt.Equal(at.Add(time.Hour)) {
					t.Fatalf("times = %v, %v, err = %v", since, switchAt, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v; want it to name %s", err, c.want)
			}
		})
	}
}
