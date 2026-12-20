package cmd

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	k8speopleeater "github.com/steveyegge/gastown/deploy/k8s/peopleeater"
)

// townPeopleEaterRenderFlags holds the flags' values, which cobra fills in before RunE runs.
var townPeopleEaterRenderFlags struct{ namespace, image, secretName, claimName, size, storageClass *string }

var townPeopleEaterRenderCmd = &cobra.Command{
	Use:   "people-eater-render",
	Short: "Print the people-eater manifest stream to standard output, applying nothing",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		f := townPeopleEaterRenderFlags
		c := k8speopleeater.Config{Namespace: *f.namespace, Image: *f.image, SecretName: *f.secretName, ClaimName: *f.claimName}
		return runTownPeopleEaterRender(cmd.OutOrStdout(), c, *f.size, *f.storageClass)
	},
}

func init() {
	f, flags := &townPeopleEaterRenderFlags, townPeopleEaterRenderCmd.Flags()
	f.namespace = flags.String("namespace", "gt", "the namespace every document is rendered into")
	f.image = flags.String("image", "", "people-eater's image by digest (repo@sha256:<hex>); a tag is refused")
	f.secretName = flags.String("secret-name", "people-eater", "the Secret the Deployment mounts; the operator creates it, never this command")
	f.claimName = flags.String("claim-name", "people-eater-data", "the PersistentVolumeClaim the ledger lives on")
	f.size = flags.String("size", "1Gi", "the claim's storage request")
	f.storageClass = flags.String("storage-class", k8sdaemon.DefaultStorageClass, "the claim's storage class")
	_ = townPeopleEaterRenderCmd.MarkFlagRequired("image")
	townCmd.AddCommand(townPeopleEaterRenderCmd)
}

// runTownPeopleEaterRender writes the four documents to w; Render validates first, so a refusal writes nothing.
func runTownPeopleEaterRender(w io.Writer, c k8speopleeater.Config, size, class string) error {
	if err := k8speopleeater.Render(w, c, size, class); err != nil {
		return fmt.Errorf("gt town people-eater-render: %w", err)
	}
	return nil
}
