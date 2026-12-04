package git

import "fmt"

// IsShallow reports whether the repository is shallow: a clone fetched with a
// depth limit or another repository whose history was cut off. rev-parse
// --is-shallow-repository answers "true" or "false"; a failed run is that
// error, and any other answer is an error too, so a shallow state that could
// not be read is never read as "not shallow".
func (g *Git) IsShallow() (bool, error) {
	out, err := g.run("rev-parse", "--is-shallow-repository")
	if err != nil {
		return false, err
	}
	switch out {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, fmt.Errorf("git rev-parse --is-shallow-repository answered %q, not true or false", out)
}
