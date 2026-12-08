package sbxcreds

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// reachableAPIServer is the sandbox cluster's API server as the Mac and the deployer reach it:
// kind publishes it on this fixed loopback address and port (deploy/k8s/kind/common.sh API_PORT).
const reachableAPIServer = "https://127.0.0.1:28444"

// serverLine matches a kubeconfig server line, capturing the value that is the only part replaced.
var serverLine = regexp.MustCompile(`(?m)^[ \t]*server:[ \t]+(\S+)[ \t\r]*$`)

// Issue runs the request's kubeadm argv through run, refuses output that does not carry a client
// certificate, writes the printed kubeconfig to path with its server line set to the reachable API
// server and returns the certificate's subject and not-after. Every refusal returns zero values,
// and a refusal before the write leaves path untouched; a write error is returned as
// writeKubeconfig reports it. The output holds the key, so the runner's error is not wrapped: its
// text can quote the output.
func Issue(ctx context.Context, run func(ctx context.Context, argv []string) ([]byte, error), req Request, path string) (subject string, notAfter time.Time, err error) {
	argv, err := req.Argv()
	if err != nil {
		return "", time.Time{}, fmt.Errorf("the request is refused: %w", err)
	}
	out, err := run(ctx, argv)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("kubeadm printed no kubeconfig for client %q", req.ClientName)
	}
	subject, notAfter, err = certInfo(out)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("the printed kubeconfig is refused: %w", err)
	}
	out, err = withReachableServer(out)
	if err != nil {
		return "", time.Time{}, err
	}
	if err := writeKubeconfig(path, out); err != nil {
		return "", time.Time{}, err
	}
	return subject, notAfter, nil
}

// withReachableServer returns doc with the value of its server line replaced by reachableAPIServer;
// every other byte is kept as printed. A document that does not have exactly one server line is
// refused. A refusal names the shape only: doc holds the client key, so none of it is quoted.
func withReachableServer(doc []byte) ([]byte, error) {
	matches := serverLine.FindAllSubmatchIndex(doc, -1)
	switch {
	case len(matches) == 0:
		return nil, errors.New("the printed kubeconfig does not have exactly one server line")
	case len(matches) > 1:
		return nil, errors.New("the printed kubeconfig has more than one server line")
	}
	value := matches[0]
	out := make([]byte, 0, len(doc)-(value[3]-value[2])+len(reachableAPIServer))
	out = append(out, doc[:value[2]]...)
	out = append(out, reachableAPIServer...)
	out = append(out, doc[value[3]:]...)
	return out, nil
}
