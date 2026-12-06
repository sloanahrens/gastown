package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/internal/secretpreflight"
	"github.com/steveyegge/gastown/internal/update"
)

// townClusterPreflightCmd is `gt town cluster preflight`, registered by init below.
var townClusterPreflightCmd = newTownClusterPreflightCmd()

// newTownClusterPreflightCmd builds the command over checkRenderedSecrets.
func newTownClusterPreflightCmd() *cobra.Command {
	var render, kubeContext string
	cmd := &cobra.Command{
		Use:   "preflight",
		Short: "Check that the cluster holds each Secret the rendered Deployments mount",
		Long: `Check that the cluster behind --kube-context holds each Secret the Deployments in
the --render directory mount as a volume. Only those volume-mounted Secrets of
Deployments are checked, not a Secret named by env or envFrom, or one of another kind.

It prints present or missing for each Secret, then the count checked, or no
mounted Secrets when none is mounted. It exits non-zero when any is missing.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return checkRenderedSecrets(cmd.Context(), realRunFunc(), kubeContext, render, cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVar(&render, "render", "", "the directory a render wrote (required)")
	cmd.Flags().StringVar(&kubeContext, "kube-context", "", "the kubeconfig context of the cluster to ask (required)")
	// Each flag is defined just above, and MarkFlagRequired's only error is an
	// unknown name, so marking them cannot fail.
	_ = cmd.MarkFlagRequired("render")
	_ = cmd.MarkFlagRequired("kube-context")
	return cmd
}

func init() {
	townClusterCmd.AddCommand(townClusterPreflightCmd)
}

// renderedMountedSecrets returns the Secrets the rendered Deployments in dir mount,
// once each. It refuses a file it cannot read, a subdirectory or a file with an
// extension other than .yaml or .yml (a render writes a flat directory of YAML),
// and a directory with no Deployment.
func renderedMountedSecrets(dir string) ([]planMountedSecret, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("cannot read the rendered directory %s: %w", dir, err)
	}
	var bodies [][]byte
	deployments := 0
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if entry.IsDir() {
			return nil, fmt.Errorf("the rendered directory %s holds the subdirectory %s, and a render writes a flat directory", dir, path)
		}
		if ext := filepath.Ext(entry.Name()); ext != ".yaml" && ext != ".yml" {
			return nil, fmt.Errorf("the rendered file %s has the extension %q, and only .yaml and .yml files are read", path, ext)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("cannot read the rendered file %s: %w", path, err)
		}
		kind, err := planRenderedKind(raw)
		if err != nil {
			return nil, fmt.Errorf("the rendered file %s: %w", path, err)
		}
		if kind == "Deployment" {
			deployments++
		}
		bodies = append(bodies, raw)
	}
	if deployments == 0 {
		return nil, fmt.Errorf("the rendered directory %s holds no Deployment document, so no Secret it mounts can be checked", dir)
	}
	return planMountedSecrets(bodies)
}

// planRenderedKind is the kind of a file's one document, or "" when it is empty.
// A second document is refused: planMountedSecrets reads only the first.
func planRenderedKind(raw []byte) (string, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var doc map[string]any
	err := dec.Decode(&doc)
	if errors.Is(err, io.EOF) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("cannot parse its document: %w", err)
	}
	var next any
	err = dec.Decode(&next)
	if err == nil {
		return "", errors.New("holds more than one document, and only the first would be checked")
	}
	if !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("cannot parse its second document: %w", err)
	}
	kind, _ := doc["kind"].(string)
	return kind, nil
}

// checkRenderedSecrets asks the cluster behind kubeContext for each Secret the
// rendered Deployments in dir mount, writing `present <namespace>/<name>` or
// `missing <namespace>/<name>` per Secret and asking every namespace even after
// a missing one. When the Deployments mount a Secret it writes, last, `checked
// <n> volume-mounted Secrets of Deployments`, so a pass is not read as covering
// the Secrets named by env or envFrom, or another kind, which it does not read.
// It returns an error when the render or a read fails, or any Secret is missing,
// and never reads a failed read as missing. A render with no mounted Secret
// writes `no mounted Secrets` and returns nil.
func checkRenderedSecrets(ctx context.Context, kube update.RunFunc, kubeContext, dir string, out io.Writer) error {
	mounted, err := renderedMountedSecrets(dir)
	if err != nil {
		return err
	}
	var lines, missing []string
	if len(mounted) == 0 {
		lines = append(lines, "no mounted Secrets")
	}
	names := map[string][]string{}
	var order []string
	for _, mount := range mounted {
		if _, ok := names[mount.namespace]; !ok {
			order = append(order, mount.namespace)
		}
		names[mount.namespace] = append(names[mount.namespace], mount.name)
	}
	runner := renderedSecretRunner(kube)
	for _, namespace := range order {
		absent, err := secretpreflight.Missing(ctx, runner, kubeContext, namespace, names[namespace])
		if err != nil {
			return fmt.Errorf("checking the Secrets the Deployments mount in namespace %s (%s): %w", namespace, strings.Join(names[namespace], ", "), err)
		}
		isAbsent := make(map[string]bool, len(absent))
		for _, name := range absent {
			isAbsent[name] = true
		}
		for _, name := range names[namespace] {
			verb := "present"
			if isAbsent[name] {
				verb = "missing"
				missing = append(missing, namespace+"/"+name)
			}
			lines = append(lines, verb+" "+namespace+"/"+name)
		}
	}
	if len(mounted) > 0 {
		lines = append(lines, fmt.Sprintf("checked %d volume-mounted Secrets of Deployments", len(mounted)))
	}
	if _, err := fmt.Fprintln(out, strings.Join(lines, "\n")); err != nil {
		return fmt.Errorf("writing the preflight result: %w", err)
	}
	if len(missing) > 0 {
		return fmt.Errorf("the cluster behind context %s does not hold mounted Secrets: %s", kubeContext, strings.Join(missing, ", "))
	}
	return nil
}

// renderedSecretRunner reads through kube under the context Missing names,
// keeping its --context argument, and carries a failed exit's status so only
// NotFound reads as absent.
func renderedSecretRunner(kube update.RunFunc) secretpreflight.Runner {
	return func(ctx context.Context, name string, args ...string) ([]byte, error) {
		out, exit, err := kube(ctx, "", nil, name, args...)
		if err != nil {
			return nil, err
		}
		if exit != 0 {
			return []byte(out), &planSecretExit{code: exit}
		}
		return []byte(out), nil
	}
}
