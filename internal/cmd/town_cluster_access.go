package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/update"
)

// clusterAccessEntry is one permission a saved plan needs from one deployer identity:
// verbs on one object, or on one Secret a planned Deployment mounts. Namespace is "" for a cluster-scoped object.
type clusterAccessEntry struct {
	Identity  deployercred.Identity
	Namespace string
	Resource  string
	Name      string
	Verbs     []string
}

// clusterAccessScoped holds the cluster-scoped kinds of clusterTargetKinds by singular spelling.
var clusterAccessScoped = map[string]bool{"namespace": true, "priorityclass": true, "customresourcedefinition": true, "clusterrole": true, "clusterrolebinding": true, "validatingadmissionpolicy": true, "validatingadmissionpolicybinding": true}

// clusterAccessIdentity is the deployer identity that applies each plan phase.
var clusterAccessIdentity = map[string]deployercred.Identity{planPhaseStatic: deployercred.IdentityPolicy, planPhaseWorkloads: deployercred.IdentityApply}

// clusterAccessNeeds lists, in the plan's file order, the permissions a saved plan needs
// per deployer identity: each object's, then get on each Secret a planned Deployment mounts.
// It reads no cluster, and a file it cannot read is an error, never skipped.
func clusterAccessNeeds(files []planRecordFile, bodies map[string][]byte) ([]clusterAccessEntry, error) {
	var entries []clusterAccessEntry
	var all [][]byte
	for _, file := range files {
		body, ok := bodies[file.Name]
		if !ok {
			return nil, fmt.Errorf("gt town cluster access: %s has no bytes, so its permissions cannot be listed", file.Name)
		}
		all = append(all, body)
		entry, err := clusterAccessObject(file, body)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	mounted, err := planMountedSecrets(all)
	if err != nil {
		return nil, fmt.Errorf("gt town cluster access: %w", err)
	}
	for _, mount := range mounted {
		entries = append(entries, clusterAccessEntry{Identity: deployercred.IdentityApply, Namespace: mount.namespace, Resource: "secrets", Name: mount.name, Verbs: []string{"get"}})
	}
	return entries, nil
}

// clusterAccessObject is one plan file's entry: get, create and patch on its resource,
// and list and watch too for a Deployment or StatefulSet.
func clusterAccessObject(file planRecordFile, body []byte) (clusterAccessEntry, error) {
	identity, ok := clusterAccessIdentity[file.Phase]
	if !ok {
		return clusterAccessEntry{}, fmt.Errorf("gt town cluster access: %s is in phase %q, which is not a plan phase", file.Name, file.Phase)
	}
	var doc struct {
		Kind     string `yaml:"kind"`
		Metadata struct {
			Name      string `yaml:"name"`
			Namespace string `yaml:"namespace"`
		} `yaml:"metadata"`
	}
	if err := yaml.Unmarshal(body, &doc); err != nil {
		return clusterAccessEntry{}, fmt.Errorf("gt town cluster access: cannot read %s, so its permissions cannot be listed: %w", file.Name, err)
	}
	resource, known := "", false
	for _, pair := range clusterTargetKinds {
		if pair.singular == strings.ToLower(doc.Kind) {
			resource, known = pair.plural, true
		}
	}
	if !known {
		return clusterAccessEntry{}, fmt.Errorf("gt town cluster access: %s: the kind %q has no known resource name, so its permissions cannot be listed", file.Name, doc.Kind)
	}
	name, namespace := doc.Metadata.Name, doc.Metadata.Namespace
	cluster := clusterAccessScoped[strings.ToLower(doc.Kind)]
	switch {
	case name == "":
		return clusterAccessEntry{}, fmt.Errorf("gt town cluster access: %s in %s has no name, so its permissions cannot be listed", doc.Kind, file.Name)
	case cluster && namespace != "":
		return clusterAccessEntry{}, fmt.Errorf("gt town cluster access: cluster-scoped %s %s names namespace %q", doc.Kind, name, namespace)
	case !cluster && namespace == "":
		return clusterAccessEntry{}, fmt.Errorf("gt town cluster access: namespaced %s %s names no namespace", doc.Kind, name)
	}
	verbs := []string{"get", "create", "patch"}
	if doc.Kind == "Deployment" || doc.Kind == "StatefulSet" {
		verbs = append(verbs, "list", "watch")
	}
	return clusterAccessEntry{Identity: identity, Namespace: namespace, Resource: resource, Name: name, Verbs: verbs}, nil
}

// clusterAccessGroup is the organization every deployer certificate carries; deployercred keeps it unexported.
const clusterAccessGroup = "gt-deployers"

// readClusterAccessPlan lists the permissions the plan in planDir needs, from plan.json and each file it names.
// A file must be one name in planDir. It calls no cluster.
func readClusterAccessPlan(planDir string) ([]clusterAccessEntry, error) {
	data, err := os.ReadFile(filepath.Join(planDir, planFileName))
	if err != nil {
		return nil, fmt.Errorf("gt town cluster access: the plan record cannot be read, so nothing was checked: %w", err)
	}
	var record planRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, errors.New("gt town cluster access: the plan record is not a plan record, so nothing was checked")
	}
	bodies := make(map[string][]byte, len(record.Files))
	for _, file := range record.Files {
		if filepath.Base(file.Name) != file.Name {
			return nil, fmt.Errorf("gt town cluster access: the plan names %q, which is not a file in the plan directory", file.Name)
		}
		body, err := os.ReadFile(filepath.Join(planDir, file.Name))
		if err != nil {
			return nil, fmt.Errorf("gt town cluster access: the plan file %s cannot be read, so nothing was checked: %w", file.Name, err)
		}
		bodies[file.Name] = body
	}
	return clusterAccessNeeds(record.Files, bodies)
}

// clusterAccessFlagShaped returns the first of an entry's kubectl values that starts with '-',
// and "" when every one is safe to pass as an argument rather than read as a flag.
func clusterAccessFlagShaped(entry clusterAccessEntry) string {
	for _, value := range append([]string{entry.Resource, entry.Name, entry.Namespace}, entry.Verbs...) {
		if strings.HasPrefix(value, "-") {
			return value
		}
	}
	return ""
}

// clusterAccessCheck asks the cluster whether each entry's identity may do each of its verbs, and prints each refused entry.
// Only yes with exit 0 allows and no refuses; any other answer fails with kubectl's output, never read as yes.
func clusterAccessCheck(ctx context.Context, kube update.RunFunc, out io.Writer, kubeconfig string, entries []clusterAccessEntry) error {
	if kubeconfig == "" {
		return errors.New("gt town cluster access: --kubeconfig is empty, so kubectl would read its own default config; nothing was checked")
	}
	if len(entries) == 0 {
		return errors.New("gt town cluster access: the plan needs no permissions, so nothing was checked")
	}
	refused := 0
	for _, entry := range entries {
		if bad := clusterAccessFlagShaped(entry); bad != "" {
			return fmt.Errorf("gt town cluster access: %q starts with -, so kubectl would read it as a flag; nothing was checked", bad)
		}
		ref := entry.Resource + "/" + entry.Name
		var denied []string
		for _, verb := range entry.Verbs {
			args := []string{"--kubeconfig", kubeconfig, "auth", "can-i", verb, ref, "--as", string(entry.Identity), "--as-group", clusterAccessGroup}
			if entry.Namespace != "" {
				args = append(args, "-n", entry.Namespace)
			}
			output, exit, err := kube(ctx, "", nil, "kubectl", args...)
			switch answer := strings.TrimSpace(output); {
			case err == nil && answer == "yes" && exit == 0:
			case err == nil && answer == "no":
				denied = append(denied, verb)
			default:
				return fmt.Errorf("gt town cluster access: kubectl printed %q (exit %d, error %v) for whether %s may %s %s, which is neither yes nor no", output, exit, err, entry.Identity, verb, ref)
			}
		}
		if len(denied) > 0 {
			refused++
			target := ref
			if entry.Namespace != "" {
				target += " in namespace " + entry.Namespace
			}
			fmt.Fprintf(out, "refused: %s may not %s %s\n", entry.Identity, strings.Join(denied, ", "), target)
		}
	}
	if refused > 0 {
		return fmt.Errorf("gt town cluster access: %d of %d entries are refused, so the plan's deployers lack permissions it needs", refused, len(entries))
	}
	return nil
}

// newTownClusterAccessCmd builds `gt town cluster access` over kube, the runner it asks kubectl through.
// Its flags are locals, so a test can build a command without touching package state.
func newTownClusterAccessCmd(kube update.RunFunc) *cobra.Command {
	var planDir, kubeconfig string
	cmd := &cobra.Command{
		Use:   "access",
		Short: "Check whether each deployer identity may do what a plan needs",
		Long:  "Ask the cluster, by impersonating each deployer identity in gt-deployers, whether it may do each verb a saved plan needs. Each refused entry is printed and the command exits non-zero. It changes nothing.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runTownClusterAccess(cmd.Context(), kube, cmd.OutOrStdout(), planDir, kubeconfig)
		},
	}
	cmd.Flags().StringVar(&planDir, "plan", "", "the plan directory holding plan.json and its files (required)")
	cmd.Flags().StringVar(&kubeconfig, "kubeconfig", "", "an admin kubeconfig that may impersonate the deployer identities (required)")
	// Each flag is defined just above, and MarkFlagRequired's only error is an unknown name.
	_ = cmd.MarkFlagRequired("plan")
	_ = cmd.MarkFlagRequired("kubeconfig")
	return cmd
}

// runTownClusterAccess reads the plan's permissions, then asks the cluster about each entry.
// A plan it cannot read is an error, never a plan with nothing to check.
func runTownClusterAccess(ctx context.Context, kube update.RunFunc, out io.Writer, planDir, kubeconfig string) error {
	entries, err := readClusterAccessPlan(planDir)
	if err != nil {
		return err
	}
	return clusterAccessCheck(ctx, kube, out, kubeconfig, entries)
}

func init() {
	townClusterCmd.AddCommand(newTownClusterAccessCmd(realRunFunc()))
}
