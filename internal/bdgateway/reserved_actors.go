package bdgateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// ErrActorReserved is Check's refusal of a reserved actor named by a token that
// is not operator class.
var ErrActorReserved = errors.New("bdgateway: actor is reserved to the operator")

// ReservedActors is the set of actor names only an operator token may speak as.
// The names are the operator's, so they live in a file outside the repository,
// and a nil *ReservedActors reserves nothing.
type ReservedActors struct {
	names map[string]bool
}

// LoadReservedActors reads the reserved-actor list at path, a JSON array of
// non-empty strings. Every error names the path and what was wrong with the
// file, never a name from it: the list is the operator's, and the error may be
// logged.
func LoadReservedActors(path string) (*ReservedActors, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("bdgateway: reserved actors %s: %w", path, err)
	}
	// The file is decoded into any and checked element by element, so a
	// json.UnmarshalTypeError never reaches an error message.
	var raw any
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("bdgateway: reserved actors %s: not valid JSON", path)
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("bdgateway: reserved actors %s: not a JSON array of strings", path)
	}
	r := &ReservedActors{names: make(map[string]bool, len(list))}
	for i, v := range list {
		name, ok := v.(string)
		if !ok || name == "" {
			return nil, fmt.Errorf("bdgateway: reserved actors %s: element %d is not a non-empty string", path, i)
		}
		r.names[name] = true
	}
	return r, nil
}

// Check returns nil when a token of class may speak as actor. Only the operator
// class may speak as a reserved actor: any other class naming one is refused
// with an error wrapping ErrActorReserved, so a request cannot claim an
// operator's decision by naming it.
func (r *ReservedActors) Check(class TokenClass, actor string) error {
	if r == nil || class == TokenOperator || !r.names[actor] {
		return nil
	}
	return fmt.Errorf("%w: %s token may not speak as %s", ErrActorReserved, class, actor)
}
