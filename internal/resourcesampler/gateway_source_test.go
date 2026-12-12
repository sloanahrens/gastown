package resourcesampler

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/workspaceid"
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

// gatewayRowWant is the row GatewayRows must build for one component, spelled
// out so the test pins the schema rather than the function's construction.
func gatewayRowWant(component, ts string, mem int64, limit *int64) Row {
	cluster := "gt-sbx"
	return Row{V: SchemaVersion, TS: ts, IntervalS: 60, Source: "sandbox", Class: "sandbox", Component: component,
		Name: "openshell-0", Cluster: &cluster, Workspace: workspaceid.CustomerZero, MemBytes: mem, MemLimitBytes: limit}
}

func TestGatewayRows(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.December, 12, 5, 56, 7, 0, time.FixedZone("UTC+5", 5*60*60))
	const ts = "2026-12-12T00:56:07Z"
	t.Run("with a limit", func(t *testing.T) {
		t.Parallel()
		limit := int64(1073741824)
		reading := GatewayReading{CurrentBytes: 536870912, PeakBytes: 2147483648, LimitBytes: &limit}
		want := []Row{gatewayRowWant("gateway", ts, 536870912, &limit), gatewayRowWant("gateway-peak", ts, 2147483648, &limit)}
		if got := GatewayRows(reading, now); !reflect.DeepEqual(got, want) {
			t.Fatalf("GatewayRows(current %d, limit %d) = %+v; want %+v", reading.CurrentBytes, limit, got, want)
		}
	})
	t.Run("nil limit", func(t *testing.T) {
		t.Parallel()
		reading := GatewayReading{CurrentBytes: 536870912, PeakBytes: 2147483648}
		want := []Row{gatewayRowWant("gateway", ts, 536870912, nil), gatewayRowWant("gateway-peak", ts, 2147483648, nil)}
		if got := GatewayRows(reading, now); !reflect.DeepEqual(got, want) {
			t.Fatalf("GatewayRows(nil limit) = %+v; want %+v", got, want)
		}
	})
	t.Run("no shared pointer", func(t *testing.T) {
		t.Parallel()
		own := int64(1073741824)
		reading := GatewayReading{CurrentBytes: 536870912, PeakBytes: 2147483648, LimitBytes: &own}
		first, second := GatewayRows(reading, now), GatewayRows(reading, now)
		limits := []*int64{reading.LimitBytes, first[0].MemLimitBytes, first[1].MemLimitBytes, second[0].MemLimitBytes, second[1].MemLimitBytes}
		for i := range limits {
			for j := i + 1; j < len(limits); j++ {
				if limits[i] == limits[j] {
					t.Fatalf("limit pointers %d and %d are the same; each row needs its own copy", i, j)
				}
			}
		}
	})
}
