package resourcesampler

import (
	"reflect"
	"testing"
	"time"
)

func TestParseStatsSummary(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 24, 13, 30, 0, 0, time.UTC)
	usage, other, mem, small := int64(1234567890), int64(42), int64(5368709120), int64(1024)
	twoPods := `{"node":{"nodeName":"worker"},"pods":[` +
		`{"podRef":{"name":"runner","namespace":"gastown"},"containers":[{"name":"runner","cpu":{"time":"2026-12-24T13:30:00Z","usageCoreNanoSeconds":1234567890},"memory":{"time":"2026-12-24T13:30:00Z","workingSetBytes":5368709120}},{"name":"dind","cpu":{"usageCoreNanoSeconds":42}}]},` +
		`{"podRef":{"name":"build","namespace":"ci"},"containers":[{"name":"step","memory":{"workingSetBytes":1024}},{"name":"pause","cpu":{},"memory":{}}]}]}`
	for _, tc := range []struct {
		name, summary string
		want          []ContainerReading
		fail          bool
	}{
		{
			name:    "two pods give one reading per container with absent values marked",
			summary: twoPods,
			want: []ContainerReading{
				{Pod: "runner", Namespace: "gastown", Container: "runner", CPUUsageCoreNanoSeconds: &usage, CPUTime: &at, MemoryWorkingSetBytes: &mem},
				{Pod: "runner", Namespace: "gastown", Container: "dind", CPUUsageCoreNanoSeconds: &other},
				{Pod: "build", Namespace: "ci", Container: "step", MemoryWorkingSetBytes: &small},
				{Pod: "build", Namespace: "ci", Container: "pause"},
			},
		},
		{name: "unparsable JSON", summary: `{"pods":[`, fail: true},
		{name: "non-integer count", summary: `{"pods":[{"podRef":{"name":"p","namespace":"n"},"containers":[{"name":"c","cpu":{"usageCoreNanoSeconds":"lots"}}]}]}`, fail: true},
		{name: "negative cpu count", summary: `{"pods":[{"podRef":{"name":"p","namespace":"n"},"containers":[{"name":"c","cpu":{"usageCoreNanoSeconds":-1}}]}]}`, fail: true},
		{name: "negative memory count", summary: `{"pods":[{"podRef":{"name":"p","namespace":"n"},"containers":[{"name":"c","memory":{"workingSetBytes":-1}}]}]}`, fail: true},
		{name: "bad cpu.time", summary: `{"pods":[{"podRef":{"name":"p","namespace":"n"},"containers":[{"name":"c","cpu":{"time":"soon"}}]}]}`, fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseStatsSummary(tc.summary)
			if (err != nil) != tc.fail || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ParseStatsSummary(%q) = %+v, %v; want %+v, failing %t", tc.summary, got, err, tc.want, tc.fail)
			}
		})
	}
}
