package cmd

import (
	"reflect"
	"slices"
	"strings"
)

// recordLiveCleared holds the keys assembleLiveFlags fixes empty because no live
// object holds them. lostRecordKeys never names one of these keys.
var recordLiveCleared = []struct{ key, reason string }{
	{"dir", "a live record has no local render paths"},
	{"out", "a live record has no local render paths"},
	{"namespace", "the render applies its default namespace when it is empty"},
	{"rehearsal", "a live render is never a rehearsal"},
	{"with_helper", "a live render has no helper"},
	{"include_static", "a live render has no static set"},
}

// lostRecordKeys names the json keys that joined would drop from old's record:
// non-zero in old, zero in joined, and not in recordLiveCleared. A key that
// changes between two non-zero values, or that old never held, is not lost.
func lostRecordKeys(old, joined clusterRenderFlags) []string {
	oldRecord := reflect.ValueOf(old.record())
	joinedRecord := reflect.ValueOf(joined.record())
	typ := oldRecord.Type()
	var lost []string
	for i := range typ.NumField() {
		key, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if key == "" || key == "-" || recordLiveClearedKey(key) {
			continue
		}
		if !oldRecord.Field(i).IsZero() && joinedRecord.Field(i).IsZero() {
			lost = append(lost, key)
		}
	}
	slices.Sort(lost)
	return lost
}

// recordLiveClearedKey reports whether recordLiveCleared names key.
func recordLiveClearedKey(key string) bool {
	return slices.ContainsFunc(recordLiveCleared, func(c struct{ key, reason string }) bool {
		return c.key == key
	})
}
