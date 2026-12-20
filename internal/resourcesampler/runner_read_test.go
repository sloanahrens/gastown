package resourcesampler

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseRunnerCgroup(t *testing.T) {
	t.Parallel()
	healthy := "@@ memory.current @@\n1073741824\n@@ memory.peak @@\n2147483648\n@@ memory.max @@\n1073741824\n@@ cpu.stat @@\nusage_usec 4567890\nuser_usec 3000000\nsystem_usec 1567890\n@@ end @@\n"
	limit := int64(1073741824)
	for _, tc := range []struct {
		name, text string
		want       RunnerReading
		fail       bool
	}{
		{name: "complete read with CRLF", text: strings.ReplaceAll(healthy, "\n", "\r\n"), want: RunnerReading{CurrentBytes: 1073741824, PeakBytes: 2147483648, LimitBytes: &limit, CPUUsec: 4567890}},
		{name: "max", text: strings.Replace(healthy, "@@ memory.max @@\n1073741824\n", "@@ memory.max @@\nmax\n", 1), want: RunnerReading{CurrentBytes: 1073741824, PeakBytes: 2147483648, CPUUsec: 4567890}},
		{name: "no peak marker", text: strings.Replace(healthy, "@@ memory.peak @@\n2147483648\n", "", 1), fail: true},
		{name: "no end marker", text: strings.TrimSuffix(healthy, "@@ end @@\n"), fail: true},
		{name: "non-numeric current", text: strings.Replace(healthy, "1073741824\n", "lots\n", 1), fail: true},
		{name: "non-numeric peak", text: strings.Replace(healthy, "2147483648\n", "lots\n", 1), fail: true},
		{name: "non-numeric limit", text: strings.Replace(healthy, "@@ memory.max @@\n1073741824\n", "@@ memory.max @@\n2GiB\n", 1), fail: true},
		{name: "no usage_usec line", text: strings.Replace(healthy, "usage_usec 4567890\n", "", 1), fail: true},
		{name: "non-integer usage_usec", text: strings.Replace(healthy, "usage_usec 4567890", "usage_usec lots", 1), fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseRunnerCgroup(tc.text)
			if (err != nil) != tc.fail || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ParseRunnerCgroup(%q) = %+v, %v; want %+v, failing %t", tc.text, got, err, tc.want, tc.fail)
			}
		})
	}
}
