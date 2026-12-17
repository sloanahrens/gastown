package beads

import (
	"errors"
	"strings"
)

// MetadataEdits splits an update's metadata edits as every store applies them.
// A SetMetadata pair splits at its first =, so a value may hold =; a pair with
// no = or an empty key is an error. A key named in both set and unset is unset:
// it is dropped from the sets. An empty unset key is an error.
func MetadataEdits(set, unset []string) (map[string]string, []string, error) {
	edits := map[string]string{}
	for _, pair := range set {
		k, v, ok := strings.Cut(pair, "=")
		if !ok || k == "" {
			return nil, nil, errors.New("a SetMetadata entry needs key=value with a key")
		}
		edits[k] = v
	}
	for _, k := range unset {
		if k == "" {
			return nil, nil, errors.New("an UnsetMetadata key is empty")
		}
		delete(edits, k)
	}
	return edits, unset, nil
}

// CheckAcceptanceGuard refuses an IfAcceptance guard with no Acceptance write to
// guard: the guard is for the criteria write, so one with none would check a
// write that is not there. The trackerclient and beadsfake updates both apply it.
func CheckAcceptanceGuard(o UpdateOptions) error {
	if o.IfAcceptance != "" && o.Acceptance == nil {
		return errors.New("IfAcceptance needs Acceptance set: a guard with no criteria write")
	}
	return nil
}
