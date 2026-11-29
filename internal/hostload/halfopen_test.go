package hostload

import (
	"maps"
	"testing"
	"time"
)

// halfOpenSample has three SYN_SENT tcp rows to count; the rest are skipped.
const halfOpenSample = `Proto Recv-Q Send-Q  Local Address          Foreign Address        (state)
tcp4       0      0  192.168.1.5.52001      10.0.0.2.443           SYN_SENT
tcp4       0      0  192.168.1.5.52002      10.0.0.2.443           SYN_SENT
tcp4       0      0  192.168.1.5.52003      17.57.146.5.5223       ESTABLISHED
tcp6       0      0  192.168.1.5.52004      203.0.113.9.80         SYN_SENT
udp4       0      0  *.5353                 *.*                    SYN_SENT
tcp4       0      0  192.168.1.5.52005      SYN_SENT
`

// TestHalfOpenParse counts SYN_SENT rows by foreign address; no such row gives an empty map.
func TestHalfOpenParse(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		text string
		want map[string]int
	}{
		{halfOpenSample, map[string]int{"10.0.0.2.443": 2, "203.0.113.9.80": 1}},
		{"Proto Recv-Q Send-Q\n", map[string]int{}},
		{"Proto Recv-Q Send-Q\ntcp4 0 0 a.1 b.443 ESTABLISHED\n", map[string]int{}},
	} {
		if got, err := ParseHalfOpen(c.text); err != nil || !maps.Equal(got, c.want) {
			t.Errorf("ParseHalfOpen(%q) = %v, %v: want %v", c.text, got, err, c.want)
		}
	}
}

// TestHalfOpenRefusesWithoutHeader refuses text with no Proto line, SYN_SENT rows or not.
func TestHalfOpenRefusesWithoutHeader(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"", "tcp4 0 0 192.168.1.5.52001 10.0.0.2.443 SYN_SENT\n"} {
		if got, err := ParseHalfOpen(text); err == nil {
			t.Errorf("ParseHalfOpen(%q) = %v, nil: want an error", text, got)
		}
	}
}

// TestHalfOpenLine renders the total and the destinations in address order,
// and dests=- for a nil or empty map.
func TestHalfOpenLine(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		counts map[string]int
		want   string
	}{
		{map[string]int{"203.0.113.9.80": 1, "10.0.0.2.443": 2, "17.57.146.5.5223": 1},
			"2026-11-29T09:30:00Z half_open=4 dests=10.0.0.2.443*2,17.57.146.5.5223*1,203.0.113.9.80*1"},
		{nil, "2026-11-29T09:30:00Z half_open=0 dests=-"},
		{map[string]int{}, "2026-11-29T09:30:00Z half_open=0 dests=-"},
	} {
		if got := HalfOpenLine(time.Date(2026, 11, 29, 9, 30, 0, 0, time.UTC), c.counts); got != c.want {
			t.Errorf("HalfOpenLine(%v) = %q, want %q", c.counts, got, c.want)
		}
	}
}
