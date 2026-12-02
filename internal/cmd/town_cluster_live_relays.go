package cmd

import (
	"fmt"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// liveRelays is the daemon pod's two relay init containers' shared image and
// CPU shares, and the polecat image; each is empty when the Deployment has none.
type liveRelays struct {
	proxyImage, gatewayProxyCPU, registryProxyCPU, polecatImage string
}

// liveDaemonRelays reads the relay init containers' shared image, CPU shares and
// the polecat image the polecat-image volume projects. No relays answer empty
// fields; one relay alone or an image both do not share is an error. Piece 9 calls it.
func liveDaemonRelays(obj map[string]any) (liveRelays, error) {
	names := [2]string{k8sdaemon.RegistryProxyContainer, k8sdaemon.GatewayProxyContainer}
	var relays [2]map[string]any
	var images [2]string
	present := 0
	for i, name := range names {
		relay, err := liveContainer(obj, name, true)
		if err != nil {
			return liveRelays{}, err
		}
		if relays[i] = relay; relay != nil {
			present++
			images[i], _ = relay["image"].(string)
		}
	}
	if present == 0 {
		return liveRelays{}, nil
	}
	if present == 1 {
		return liveRelays{}, fmt.Errorf("only one of %s and %s is present, so the relays are not read", names[0], names[1])
	}
	if images[0] != images[1] || images[0] == "" {
		return liveRelays{}, fmt.Errorf("%s and %s do not run one image, so one flag cannot record both", names[0], names[1])
	}
	polecatImage, err := planPolecatImage(obj)
	if err != nil {
		return liveRelays{}, err
	}
	gatewayCPU, _ := liveResource(relays[1], "requests", "cpu")
	registryCPU, _ := liveResource(relays[0], "requests", "cpu")
	return liveRelays{proxyImage: images[0], gatewayProxyCPU: gatewayCPU, registryProxyCPU: registryCPU, polecatImage: polecatImage}, nil
}
