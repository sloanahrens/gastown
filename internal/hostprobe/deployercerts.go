package hostprobe

import "time"

// DeployerCert is when one deployer client certificate expires, published in
// the deployer_certs field of probes.json.
type DeployerCert struct {
	Name string `json:"name"`
	// NotAfter is the certificate's expiry; zero when the entry carries Err and
	// the publisher left not_after out.
	NotAfter time.Time `json:"not_after"`
	// Err is why this deployer's expiry could not be read, empty on a reading.
	Err string `json:"err"`
}
