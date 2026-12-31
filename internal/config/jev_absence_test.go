package config

import (
	"reflect"
	"strings"
	"testing"
)

// TestPatrolsConfigHasNoJevField holds that no field of PatrolsConfig has a JSON
// name beginning jev_. The Jev patrols are retired and their fields removed, so
// a field left behind would be a patrol key with no reader. Raw-JSON fields are
// checked too, since a retired key is often declared that way.
func TestPatrolsConfigHasNoJevField(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeOf(PatrolsConfig{})
	if typ.NumField() == 0 {
		t.Fatal("PatrolsConfig has no field, so the check proves nothing")
	}
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if strings.HasPrefix(name, "jev_") {
			t.Errorf("PatrolsConfig.%s has JSON name %q, want no jev_ field", f.Name, name)
		}
	}
}
