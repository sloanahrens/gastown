package taskmap

// Placement for gt town gateway-calls, which prints the bd gateway's recent
// call log so a bird can read it without a shell in the gateway pod.
// Group judgement: it inspects town infrastructure, as the other town commands
// do, so it takes host.
func init() {
	Register(
		Entry{Path: "town gateway-calls", Group: "host", Use: "Use this when a bird must read the bd gateway's recent call log and cannot open a shell in the gateway pod.", Check: "each printed line is one call record from the last 15 minutes, oldest first"},
	)
}
