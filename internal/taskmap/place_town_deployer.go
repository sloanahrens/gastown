package taskmap

// The entries for gt town deployer. The credential is made on the host by the
// deployer user, so the host commands sit in host with the other town commands;
// approve is the in-cluster step the approver CronJob runs.
func init() {
	Register(
		Entry{Path: "town deployer", Group: "host", Use: "Use this to find the host-side steps that make the deployer's cluster credential as the deployer user, the break-glass way into the control cluster."},
		Entry{Path: "town deployer csr", Group: "host", Use: "Use this when the deployer user needs a client key and a CertificateSigningRequest for the break-glass operator to sign, to write the key into the verified credential directory and print the request.", Check: "the key lands 0600 at <dir>/<name>.key and the printed YAML names the identity; the command refuses inside a pod or as a user other than --as-user"},
		Entry{Path: "town deployer kubeconfig", Group: "host", Use: "Use this once the operator has the signed certificate: it stores the certificate beside the key and writes the deployer's kubeconfig into the verified credential directory.", Check: "the kubeconfig lands 0600 at <dir>/<name>.kubeconfig naming <dir>/<name>.crt and <dir>/<name>.key by path; an unreadable --ca or --cert is an error naming the file, the admin context name is refused, and the command refuses inside a pod or as a user other than --as-user"},
		Entry{Path: "town deployer request", Group: "host", Use: "Use this to ask the deployer for a plan, an apply or a rollback: it writes one request file into the deployer's inbox and prints the id and the answers path.", Check: "the file is <inbox>/<id>.json and parses with the inbox schema"},
		Entry{Path: "town deployer snapshot", Group: "host", Use: "Use this when the operator's account is about to ask the deployer for a plan: it writes the plan's inputs from this town into the shared snapshot directory.", Check: "the four files are under --out and their relative names are printed"},
		Entry{Path: "town deployer serve", Group: "host", Use: "Use this to answer one request from the deployer's inbox: it runs the request's plan, apply or rollback steps, writes the answer and moves the request to done.", Check: "the request leaves --inbox, its answer lands at <answers>/<id>.json and the status line names it; without --once or wired steps the command refuses and changes nothing"},
		Entry{Path: "town deployer approve", Group: "host", Use: "Use this to run the in-cluster step the approver CronJob runs: it approves the deployer's certificate renewal requests on the cluster API as the approver's ServiceAccount.", Check: "the command refuses outside a pod before reading anything; inside a pod it prints one line per action (approved <name>, denied <name>: <reason>, or failed <name>: <error>) and returns an error when a call failed; with no cluster client wired it returns the not-wired error"},
		Entry{Path: "town deployer admin-check", Group: "host", Use: "Use this to find a kubeconfig context that reaches the control cluster with an embedded credential, once the deployer works and the admin entry is to come out.", Check: "each result line names only a context and a user; the command exits 1 on a finding or a kubeconfig it could not read, and refuses inside a pod"},
	)
}
