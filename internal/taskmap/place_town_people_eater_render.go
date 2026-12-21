package taskmap

// Placement for gt town people-eater-render. Group judgement: it prints the deploy manifests, placed
// with gt town cluster render, which is host.
func init() {
	Register(
		Entry{Path: "town people-eater-render", Group: "host", Use: "Use this when the people-eater service is being deployed or changed, to print the claim, Service, Deployment, the two NetworkPolicies and the weekly funnel CronJob for it so they can be reviewed and applied.", Check: "the output has six documents and no Secret"},
	)
}
