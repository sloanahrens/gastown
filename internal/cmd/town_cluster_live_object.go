package cmd

import "fmt"

// livePodSpecPath names where a decoded Deployment holds its pod spec.
const livePodSpecPath = "spec.template.spec"

// livePodSpec is the pod spec a decoded Deployment holds at spec.template.spec.
// A field that is missing or not an object is an error naming the path, since
// every accessor here reads nothing else.
func livePodSpec(obj map[string]any) (map[string]any, error) {
	spec := obj
	for _, field := range []string{"spec", "template", "spec"} {
		child, ok := spec[field].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s is missing or not an object", livePodSpecPath)
		}
		spec = child
	}
	return spec, nil
}

// liveNamed is the entry named name in the pod spec's field list. An absent list
// or name answers nil and no error; a malformed field or a duplicate name is an error.
func liveNamed(obj map[string]any, field, name string) (map[string]any, error) {
	pod, err := livePodSpec(obj)
	if err != nil {
		return nil, err
	}
	raw, present := pod[field]
	if !present {
		return nil, nil
	}
	entries, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s.%s is not a list", livePodSpecPath, field)
	}
	var found map[string]any
	for index, item := range entries {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s.%s[%d] is not an object", livePodSpecPath, field, index)
		}
		entryName, isString := entry["name"].(string)
		if _, present := entry["name"]; present && !isString {
			return nil, fmt.Errorf("%s.%s[%d].name is not a string", livePodSpecPath, field, index)
		}
		if entryName != name {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("%s.%s names %q twice, so the live entry is not read", livePodSpecPath, field, name)
		}
		found = entry
	}
	return found, nil
}

// liveContainer is the containers entry named name, or the initContainers entry
// when initContainer is true.
func liveContainer(obj map[string]any, name string, initContainer bool) (map[string]any, error) {
	field := "containers"
	if initContainer {
		field = "initContainers"
	}
	return liveNamed(obj, field, name)
}

// liveVolume is the volumes entry named name. An absent volume answers false;
// a malformed field or a duplicate name is an error naming the object path.
func liveVolume(obj map[string]any, name string) (map[string]any, bool, error) {
	volume, err := liveNamed(obj, "volumes", name)
	if err != nil {
		return nil, false, err
	}
	return volume, volume != nil, nil
}

// liveHostAliasIP is the ip of the hostAliases entry that lists hostname. An
// absent hostAliases field, or no entry listing hostname, answers "", false and
// no error; a malformed entry or a hostname two entries list is an error naming
// the object path.
func liveHostAliasIP(obj map[string]any, hostname string) (string, bool, error) {
	pod, err := livePodSpec(obj)
	if err != nil {
		return "", false, err
	}
	raw, present := pod["hostAliases"]
	if !present {
		return "", false, nil
	}
	entries, ok := raw.([]any)
	if !ok {
		return "", false, fmt.Errorf("%s.hostAliases is not a list", livePodSpecPath)
	}
	var ip string
	var found bool
	for index, item := range entries {
		entry, ok := item.(map[string]any)
		if !ok {
			return "", false, fmt.Errorf("%s.hostAliases[%d] is not an object", livePodSpecPath, index)
		}
		entryIP, isString := entry["ip"].(string)
		if _, present := entry["ip"]; !present || !isString {
			return "", false, fmt.Errorf("%s.hostAliases[%d].ip is not a string", livePodSpecPath, index)
		}
		rawHostnames, present := entry["hostnames"]
		if !present {
			continue
		}
		hostnames, ok := rawHostnames.([]any)
		if !ok {
			return "", false, fmt.Errorf("%s.hostAliases[%d].hostnames is not a list", livePodSpecPath, index)
		}
		listsHostname := false
		for hostIndex, hostItem := range hostnames {
			name, isString := hostItem.(string)
			if !isString {
				return "", false, fmt.Errorf("%s.hostAliases[%d].hostnames[%d] is not a string", livePodSpecPath, index, hostIndex)
			}
			if name == hostname {
				listsHostname = true
			}
		}
		if !listsHostname {
			continue
		}
		if found {
			return "", false, fmt.Errorf("%s.hostAliases has two entries that list the hostname, so the live ip is not read", livePodSpecPath)
		}
		ip, found = entryIP, true
	}
	if !found {
		return "", false, nil
	}
	return ip, true, nil
}

// liveArgAfter is the value after flag in the container's args list, and whether
// the flag is present. An absent or null args field, an empty list, or no
// occurrence of the flag answers "", false and no error; an args field that is
// not a list, an entry that is not a string, a flag with no value after it, or a
// flag two entries name is an error naming args and the flag, since this
// function receives only the container and cannot name the object path. The flag
// is its own entry and its value the next one, the form the renderer writes.
func liveArgAfter(container map[string]any, flag string) (string, bool, error) {
	rawArgs, present := container["args"]
	if !present || rawArgs == nil {
		return "", false, nil
	}
	args, ok := rawArgs.([]any)
	if !ok {
		return "", false, fmt.Errorf("args is not a list")
	}
	var value string
	var found bool
	for index, rawArg := range args {
		arg, ok := rawArg.(string)
		if !ok {
			return "", false, fmt.Errorf("args[%d] is not a string", index)
		}
		if arg != flag {
			continue
		}
		if found {
			return "", false, fmt.Errorf("args: the flag %q appears twice, so the live value is not read", flag)
		}
		if index+1 == len(args) {
			return "", false, fmt.Errorf("args: no value after %q", flag)
		}
		next, ok := args[index+1].(string)
		if !ok {
			return "", false, fmt.Errorf("args[%d] is not a string", index+1)
		}
		value, found = next, true
	}
	return value, found, nil
}

// liveResource is the quantity at resources.<kind>.<resource> of the container,
// and whether it is set. It has no error return, so a shape it cannot read
// answers absent; a quantity set to the empty string answers "", true, so unset
// stays distinct from empty.
func liveResource(container map[string]any, kind, resource string) (string, bool) {
	resources, ok := container["resources"].(map[string]any)
	if !ok {
		return "", false
	}
	quantities, ok := resources[kind].(map[string]any)
	if !ok {
		return "", false
	}
	quantity, ok := quantities[resource].(string)
	if !ok {
		return "", false
	}
	return quantity, true
}
