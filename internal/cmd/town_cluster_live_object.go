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
