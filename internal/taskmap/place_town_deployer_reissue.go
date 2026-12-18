package taskmap

// Placement for gt town deployer reissue, which reissues the deployer identities' certificates through the break-glass window.
func init() {
	Register(
		Entry{Path: "town deployer reissue", Group: "host", Use: "Use this to reissue a deployer identity's certificate at its maximum lifetime through the break-glass admin kubeconfig, when the credential is near its end; it prints each identity's notAfter, or not reissued for one the run did not reach.", Check: "each identity prints a notAfter line or a not reissued line; the command refuses inside a pod before it reads the stamp"},
	)
}
