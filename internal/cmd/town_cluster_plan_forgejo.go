package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"io"
)

// planForgejoServerFile returns the Forgejo server's Deployment forgejo, read from
// objects(host), as the plan file 99-forgejo.yaml. Only that object is encoded: the
// Service, claim and Namespace are not in the plan. An error returns no file.
func planForgejoServerFile(objects func(string) ([]map[string]any, error), host string, encode func(io.Writer, any) error) (planRunnerFile, error) {
	objs, err := objects(host)
	if err != nil {
		return planRunnerFile{}, fmt.Errorf("reading the Forgejo server's objects: %w", err)
	}
	for _, obj := range objs {
		meta, _ := obj["metadata"].(map[string]any)
		if obj["kind"] != "Deployment" || meta["name"] != "forgejo" {
			continue
		}
		var body bytes.Buffer
		if err := encode(&body, obj); err != nil {
			return planRunnerFile{}, fmt.Errorf("encoding the Forgejo server's Deployment forgejo: %w", err)
		}
		return planRunnerFile{Name: "99-forgejo.yaml", Body: body.Bytes()}, nil
	}
	return planRunnerFile{}, errors.New("the Forgejo server has no Deployment named forgejo")
}
