package question

import (
	"reflect"
	"testing"
)

// TestReleasableHolds pins the release rule: an id stays while some open
// question names it under ## Held work, and every other labeled id is
// released in order, once.
func TestReleasableHolds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		labeled []string
		open    []string
		want    []string
	}{
		{"an id an open question still names stays", []string{"gt-abc1"}, []string{"## Held work\n- gt-abc1 (the rework)"}, nil},
		{"an id no open question names is released", []string{"gt-abc1"}, []string{"## Held work\n- gt-other"}, []string{"gt-abc1"}},
		{"two questions naming the same id keep it", []string{"gt-abc1"}, []string{"## Held work\n- gt-abc1", "## Held work\n- gt-abc1"}, nil},
		{"a bullet stub line names nothing", []string{"gt-abc1", "gt-def2"}, []string{"## Held work\n- stub: gt-abc1\n## Facts\n- gt-def2"}, []string{"gt-abc1", "gt-def2"}},
		{"a prose stub line names nothing", []string{"gt-abc1"}, []string{"## Held work\nstub: split the landing gate"}, []string{"gt-abc1"}},
		{"an id under another section names nothing", []string{"gt-def2"}, []string{"## Facts\n- gt-def2"}, []string{"gt-def2"}},
		{"an empty open list releases every id", []string{"gt-abc1", "gt-def2"}, nil, []string{"gt-abc1", "gt-def2"}},
		{"a repeated labeled id is released once", []string{"gt-abc1", "gt-abc1"}, nil, []string{"gt-abc1"}},
		{"nil labeled returns nil", nil, []string{"## Held work\n- gt-abc1"}, nil},
	}
	for _, tc := range cases {
		if got := ReleasableHolds(tc.labeled, tc.open); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: ReleasableHolds(%v, %v) = %v, want %v", tc.name, tc.labeled, tc.open, got, tc.want)
		}
	}
}
