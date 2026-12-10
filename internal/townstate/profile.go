package townstate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
)

// RehearsalProfile rewrites the town settings for a rehearsal pod, where a
// seeded copy must start nothing the live daemon starts. The daemon section is
// the object under "daemon", which is where settings/config.json carries it on
// the two-file layout. Every patrol the daemon knows, named in known, has an
// object under daemon.patrols set to enabled false: a patrol the file leaves
// out gets an object with enabled false, because the daemon enables some
// patrols by default. Every other object directly under daemon.patrols is set
// to enabled false (a missing enabled becomes an explicit false), the
// reconciler object also gets shadow true, and daemon.supervisor is deleted.
// Every other key and value is left as it was: numbers are kept as their text,
// and keys come out sorted.
//
// changes names each key it changed, in patrol-name order with the supervisor
// last; a patrol that was already disabled is not a change, and neither is a
// reconciler that is already observing (enabled false, shadow true). A
// settings file that is not valid JSON, has no daemon.patrols object, or has a
// patrol that is not an object is refused, with an error that names what is
// wrong. This differs from the gt-gvr05p constraint's signature, which had no
// known list, and adds RehearsalDaemonProfile for the five-file daemon
// document.
func RehearsalProfile(settings []byte, known []string) (out []byte, changes []string, err error) {
	root, err := decodeSettings(settings)
	if err != nil {
		return nil, nil, err
	}
	daemon, _ := root["daemon"].(map[string]any)
	changes, err = profileDaemon(daemon, "settings", known)
	if err != nil {
		return nil, nil, err
	}
	return encodeSettings(root), changes, nil
}

// RehearsalDaemonProfile is RehearsalProfile for the daemon section as a
// document of its own: mayor/daemon.json on the five-file layout, whose top
// level is the object that settings/config.json carries under "daemon". It
// applies the same rules and names changes the same way, as daemon.patrols.X
// and daemon.supervisor, so the two shapes report alike.
func RehearsalDaemonProfile(doc []byte, known []string) (out []byte, changes []string, err error) {
	daemon, err := decodeSettings(doc)
	if err != nil {
		return nil, nil, err
	}
	changes, err = profileDaemon(daemon, "daemon document", known)
	if err != nil {
		return nil, nil, err
	}
	return encodeSettings(daemon), changes, nil
}

// RemoveSupervisor deletes daemon.supervisor from a settings file and leaves every
// other key and value as it was, patrols included. It is the supervisor step of
// RehearsalProfile on its own: the live cut-over seed uses it, since the live pod
// keeps the Mac's patrols. changes names the key it removed, or is empty when the
// file has no supervisor. A file that is not one JSON object is refused, as
// RehearsalProfile refuses it.
func RemoveSupervisor(settings []byte) (out []byte, changes []string, err error) {
	root, err := decodeSettings(settings)
	if err != nil {
		return nil, nil, err
	}
	var daemon map[string]any
	if raw, has := root["daemon"]; has {
		obj, ok := raw.(map[string]any)
		if !ok {
			return nil, nil, errors.New("settings: daemon is not an object")
		}
		daemon = obj
	}
	if removeSupervisor(daemon) {
		changes = []string{"daemon.supervisor"}
	}
	return encodeSettings(root), changes, nil
}

// profileDaemon applies the rehearsal rules to a daemon object in place and
// returns the keys it changed. where names the object in the error for a daemon
// object that has no patrols. A reconciler patrol is also set to observe only
// (shadow true), since the daemon reads shadow, not enabled, for whether a pass
// acts.
func profileDaemon(daemon map[string]any, where string, known []string) ([]string, error) {
	patrols, ok := daemon["patrols"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: no daemon.patrols object", where)
	}
	for _, name := range known {
		if _, has := patrols[name]; !has {
			patrols[name] = map[string]any{}
		}
	}
	var changes []string
	for _, name := range slices.Sorted(maps.Keys(patrols)) {
		patrol, ok := patrols[name].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("daemon.patrols.%s is not an object", name)
		}
		if enabled, has := patrol["enabled"]; !has || enabled != false {
			patrol["enabled"] = false
			changes = append(changes, "daemon.patrols."+name+".enabled")
		}
		if name == "reconciler" {
			if shadow, has := patrol["shadow"]; !has || shadow != true {
				patrol["shadow"] = true
				changes = append(changes, "daemon.patrols.reconciler.shadow")
			}
		}
	}
	if removeSupervisor(daemon) {
		changes = append(changes, "daemon.supervisor")
	}
	return changes, nil
}

// removeSupervisor deletes daemon.supervisor from a daemon object in place and
// reports whether there was one. A nil object has none.
func removeSupervisor(daemon map[string]any) bool {
	if _, has := daemon["supervisor"]; !has {
		return false
	}
	delete(daemon, "supervisor")
	return true
}

// encodeSettings writes a decoded document back as indented JSON.
func encodeSettings(doc map[string]any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		// Decoded JSON always encodes: every number is text the decoder
		// validated and no value can refer back to itself, so this is a bug.
		panic("encoding decoded settings: " + err.Error())
	}
	return buf.Bytes()
}

// decodeSettings reads one JSON object. Numbers stay as their text so the
// rewrite does not change them, and bytes after the object are refused.
func decodeSettings(settings []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(settings))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("settings is not valid JSON: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("settings is not valid JSON: trailing data after the object")
	}
	return root, nil
}
