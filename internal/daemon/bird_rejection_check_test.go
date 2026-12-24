package daemon

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

func TestBirdRejectionsUnrunnable(t *testing.T) {
	t.Parallel()
	err := errors.New("log unreadable")
	check := attention.Item{Key: "bird-rejections-check", Kind: attention.KindBirdRejections,
		Severity: attention.SeverityLow, Summary: "the bird rejection check cannot run: log unreadable"}
	ackedAt := time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)
	standing := attention.Item{Key: "bird-rejections:gastown/crew/owl", Kind: attention.KindBirdRejections,
		Severity: attention.SeverityLow, Summary: "bird gastown/crew/owl is over the 15% line", AckedAt: &ackedAt}
	for _, tc := range []struct {
		name string
		prev attention.State
		want []attention.Item
	}{
		{"previous bird item, check item and another kind", attention.State{Items: []attention.Item{
			standing,
			{Key: "bird-rejections-check", Kind: attention.KindBirdRejections, Summary: "the bird rejection check cannot run: old"},
			{Key: "red-main:gastown", Kind: attention.KindRedMain, Summary: "main is red"},
		}}, []attention.Item{standing, check}},
		{"no previous items", attention.State{}, []attention.Item{check}},
	} {
		if got := birdRejectionsUnrunnable(tc.prev, err); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
