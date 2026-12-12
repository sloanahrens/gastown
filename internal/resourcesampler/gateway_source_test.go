package resourcesampler

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseGatewayCgroup(t *testing.T) {
	t.Parallel()
	healthy := "@@ memory.current @@\n1073741824\n@@ memory.peak @@\n2147483648\n@@ memory.max @@\n1073741824\n@@ end @@\n"
	limit := int64(1073741824)
	for _, tc := range []struct {
		name, text string
		want       *GatewayReading
	}{
		{name: "complete read", text: healthy, want: &GatewayReading{CurrentBytes: 1073741824, PeakBytes: 2147483648, LimitBytes: &limit}},
		{name: "max", text: strings.Replace(healthy, "@@ memory.max @@\n1073741824\n", "@@ memory.max @@\nmax\n", 1), want: &GatewayReading{CurrentBytes: 1073741824, PeakBytes: 2147483648}},
		{name: "empty limit", text: strings.Replace(healthy, "@@ memory.max @@\n1073741824\n", "@@ memory.max @@\n", 1), want: &GatewayReading{CurrentBytes: 1073741824, PeakBytes: 2147483648}},
		{name: "no peak marker", text: strings.Replace(healthy, "@@ memory.peak @@\n2147483648\n", "", 1)},
		{name: "no end marker", text: strings.TrimSuffix(healthy, "@@ end @@\n")},
		{name: "non-numeric current", text: strings.Replace(healthy, "1073741824\n", "lots\n", 1)},
		{name: "negative current", text: strings.Replace(healthy, "1073741824\n", "-1\n", 1)},
		{name: "empty peak", text: strings.Replace(healthy, "2147483648\n", "", 1)},
		{name: "non-numeric limit", text: strings.Replace(healthy, "@@ memory.max @@\n1073741824\n", "@@ memory.max @@\n2GiB\n", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseGatewayCgroup(tc.text)
			if tc.want == nil {
				if err == nil || got != (GatewayReading{}) {
					t.Fatalf("ParseGatewayCgroup(%q) = %+v, %v; want an error and the zero reading", tc.text, got, err)
				}
			} else if err != nil || !reflect.DeepEqual(got, *tc.want) {
				t.Fatalf("ParseGatewayCgroup(%q) = %+v, %v; want %+v", tc.text, got, err, *tc.want)
			}
		})
	}
}
