package taskmap

// Placement for gt town cluster access, which asks the cluster, by impersonating
// each deployer identity, whether it may do what a saved plan needs. It changes nothing.
func init() {
	Register(
		Entry{Path: "town cluster access", Group: "host", Use: "Use this when a saved control-cluster plan must be checked against the deployer identities before it is applied, to print each refused identity and exit 1 when one is refused; it changes nothing.", Check: "gt town cluster access --help lists --plan and --kubeconfig"},
	)
}
