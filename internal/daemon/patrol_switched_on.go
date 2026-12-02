package daemon

import (
	"reflect"
	"sort"
	"strings"
)

// patrolsSwitchedOn returns the sorted json names of the patrols that old has
// off and now has on, so a reload can say their ticker waits for a restart (gt-gs13jw).
func patrolsSwitchedOn(old, now *DaemonPatrolConfig) []string {
	var switched []string
	t := reflect.TypeOf(PatrolsConfig{})
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		if !IsPatrolEnabled(old, name) && IsPatrolEnabled(now, name) {
			switched = append(switched, name)
		}
	}
	sort.Strings(switched)
	return switched
}
