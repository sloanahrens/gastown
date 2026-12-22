package peopleeater

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// DecideArgs is the operator's decide command: the people-eater base URL, the path of the key
// file, the decision as the decision API spells it, and the proposal id.
type DecideArgs struct {
	URL, KeyFile, Decision, ID string
}

// decideIDPattern is the shape people-eater mints for a proposal id: one to twenty lowercase
// letters, a dash, then eight lowercase hex digits.
var decideIDPattern = regexp.MustCompile(`^[a-z]{1,20}-[0-9a-f]{8}$`)

// flagNamePattern is the shape of a flag name. An unknown flag is named only when it has this
// shape; anything else is refused without being echoed, since it may be a pasted key.
var flagNamePattern = regexp.MustCompile(`^--?[a-z][a-z-]*$`)

// ParseDecideArgs parses the decide command's arguments. --url and --key-file are both required,
// each given once with a value, in either order and before or after the two words: approve or
// refuse, then the proposal id. There is no default for either flag, and it reads no file. Every
// refusal names the argument it is about and never echoes a value, since a value may be a key.
func ParseDecideArgs(args []string) (DecideArgs, error) {
	var out DecideArgs
	values := map[string]*string{"--url": &out.URL, "--key-file": &out.KeyFile}
	given := map[string]bool{}
	var words []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if field, ok := values[arg]; ok {
			if given[arg] {
				return DecideArgs{}, fmt.Errorf("peopleeater: %s is given more than once", arg)
			}
			if i+1 == len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-") {
				return DecideArgs{}, fmt.Errorf("peopleeater: %s has no value", arg)
			}
			i++
			*field = args[i]
			given[arg] = true
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return DecideArgs{}, unknownFlagError(arg, values)
		}
		words = append(words, arg)
	}
	if !given["--url"] {
		return DecideArgs{}, errors.New("peopleeater: --url is required")
	}
	if !given["--key-file"] {
		return DecideArgs{}, errors.New("peopleeater: --key-file is required")
	}
	if len(words) == 0 {
		return DecideArgs{}, errors.New("peopleeater: decision word is missing; want approve or refuse")
	}
	switch words[0] {
	case "approve":
		out.Decision = "approved"
	case "refuse":
		out.Decision = "rejected"
	default:
		return DecideArgs{}, errors.New("peopleeater: decision word must be approve or refuse")
	}
	if len(words) == 1 {
		return DecideArgs{}, errors.New("peopleeater: proposal id is missing")
	}
	if len(words) > 2 {
		return DecideArgs{}, errors.New("peopleeater: unexpected extra argument after the proposal id")
	}
	if !decideIDPattern.MatchString(words[1]) {
		return DecideArgs{}, errors.New("peopleeater: proposal id has the wrong shape")
	}
	out.ID = words[1]
	return out, nil
}

// unknownFlagError names an unrecognized flag. A known flag written with = is named as taking its
// value as the next argument, and a token that is not shaped like a flag name is not echoed.
func unknownFlagError(arg string, known map[string]*string) error {
	name, _, _ := strings.Cut(arg, "=")
	if !flagNamePattern.MatchString(name) {
		return errors.New("peopleeater: unknown flag (not a flag name)")
	}
	if _, ok := known[name]; ok {
		return fmt.Errorf("peopleeater: %s takes its value as the next argument, not after =", name)
	}
	return fmt.Errorf("peopleeater: unknown flag %s", name)
}
