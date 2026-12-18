package cmd

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// kubeconfigClusters declares only clusters, so the client key is never decoded.
type kubeconfigClusters struct {
	Clusters []struct {
		Name    string `yaml:"name"`
		Cluster struct {
			Data string `yaml:"certificate-authority-data"`
		} `yaml:"cluster"`
	} `yaml:"clusters"`
}

// readClusterCA returns the PEM CA of the first cluster; errors are fixed text, never file content.
func readClusterCA(path string) ([]byte, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the kubeconfig: %w", err)
	}
	var kc kubeconfigClusters
	if err := yaml.Unmarshal(body, &kc); err != nil {
		return nil, errors.New("parse the kubeconfig")
	}
	if len(kc.Clusters) == 0 {
		return nil, errors.New("the kubeconfig has no cluster")
	}
	data := kc.Clusters[0].Cluster.Data
	if data == "" {
		return nil, errors.New("the kubeconfig cluster has no certificate-authority-data")
	}
	ca, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return nil, errors.New("the kubeconfig certificate-authority-data is not base64")
	}
	return ca, nil
}
