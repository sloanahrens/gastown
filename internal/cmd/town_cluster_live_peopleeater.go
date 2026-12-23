package cmd

import (
	"fmt"

	k8speopleeater "github.com/steveyegge/gastown/deploy/k8s/peopleeater"
)

// livePeopleEaterImage reads the people-eater container's image, the render flag
// people_eater_image. A nil deploy answers "" with no error; a container that is
// absent, or an image that is absent, empty or not a string, is refused by name.
func livePeopleEaterImage(deploy map[string]any) (string, error) {
	if deploy == nil {
		return "", nil
	}
	container, err := liveContainer(deploy, k8speopleeater.Name, false)
	if err != nil {
		return "", err
	}
	image, ok := container["image"].(string)
	if container == nil || !ok || image == "" {
		return "", fmt.Errorf("the %q container is absent, or has no image string, so the people-eater image is not read", k8speopleeater.Name)
	}
	return image, nil
}
