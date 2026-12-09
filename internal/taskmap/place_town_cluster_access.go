package taskmap

// Placement for gt town cluster access, which asks the cluster, by impersonating
// each deployer identity, whether it may do what a saved plan needs. It changes nothing.
func init() {
	Register(
		Entry{Path: "town cluster access", Group: "host", Use: "Use this when a saved control-cluster plan may be applied, to see which deployer identity lacks a permission the plan needs.", Check: "gt town cluster access --help lists --plan and --kubeconfig"},
	)
}
