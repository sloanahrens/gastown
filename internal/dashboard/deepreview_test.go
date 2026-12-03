package dashboard

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// The dashboard carries no deep review reading (gt-6uow1l): the reader, its
// poll and its feed key are gone. An encoded state has no deepreview key, and
// neither State nor Config names a deep review field for the hub to poll, so a
// Config a page wires cannot start one. On the unchanged code those fields
// still exist, so the reflection below fails there.
func TestStateCarriesNoDeepReview(t *testing.T) {
	t.Parallel()

	raw, err := json.Marshal(NewHub(Config{}).State())
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if strings.Contains(string(raw), `"deepreview"`) {
		t.Errorf("the encoded state carries the removed deepreview key: %s", raw)
	}

	for _, typ := range []reflect.Type{reflect.TypeOf(State{}), reflect.TypeOf(Config{})} {
		for _, name := range []string{"DeepReview", "DeepReviewEvery"} {
			if _, ok := typ.FieldByName(name); ok {
				t.Errorf("%s still carries %s: the hub would start the removed reader's poll", typ, name)
			}
		}
	}
}
