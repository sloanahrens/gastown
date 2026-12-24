package resourcesampler

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseRunnerCgroup(t *testing.T) {
	t.Parallel()
	healthy := "@@ memory.current @@\n1073741824\n@@ memory.peak @@\n2147483648\n@@ memory.max @@\n1073741824\n@@ memory.stat @@\nanon 536870912\nfile 268435456\n@@ cpu.stat @@\nusage_usec 4567890\nuser_usec 3000000\nsystem_usec 1567890\n@@ end @@\n"
	limit := int64(1073741824)
	for _, tc := range []struct {
		name, text string
		want       RunnerReading
		fail       bool
	}{
		{name: "complete read with CRLF", text: strings.ReplaceAll(healthy, "\n", "\r\n"), want: RunnerReading{CurrentBytes: 1073741824, PeakBytes: 2147483648, AnonBytes: 536870912, LimitBytes: &limit, CPUUsec: 4567890}},
		{name: "max", text: strings.Replace(healthy, "@@ memory.max @@\n1073741824\n", "@@ memory.max @@\nmax\n", 1), want: RunnerReading{CurrentBytes: 1073741824, PeakBytes: 2147483648, AnonBytes: 536870912, CPUUsec: 4567890}},
		{name: "no peak marker", text: strings.Replace(healthy, "@@ memory.peak @@\n2147483648\n", "", 1), fail: true},
		{name: "no memory.stat marker", text: strings.Replace(healthy, "@@ memory.stat @@\nanon 536870912\nfile 268435456\n", "", 1), fail: true},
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

func TestRunnerReadingAnon(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, stat, wantErr string
		want                int64
	}{
		{name: "anon from memory.stat", stat: "anon 536870912\ninactive_anon 268435456\nfile 1073741824\n", want: 536870912},
		{name: "no anon line", stat: "inactive_anon 268435456\nfile 1073741824\n", wantErr: "carries no anon line"},
		{name: "anon not a count", stat: "anon lots\n", wantErr: "is not a byte count"},
		{name: "anon line with extra field", stat: "anon 536870912 1\n", wantErr: "has 3 fields"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseRunnerCgroup("@@ memory.current @@\n1073741824\n@@ memory.peak @@\n2147483648\n@@ memory.max @@\nmax\n@@ memory.stat @@\n" + tc.stat + "@@ cpu.stat @@\nusage_usec 4567890\n@@ end @@\n")
			if (tc.wantErr == "" && (err != nil || got.AnonBytes != tc.want)) || (tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr))) {
				t.Fatalf("ParseRunnerCgroup(memory.stat %q) = anon %d, %v; want anon %d and error containing %q", tc.stat, got.AnonBytes, err, tc.want, tc.wantErr)
			}
		})
	}
}
