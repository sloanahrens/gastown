package daemon

import _ "embed"

// SecretsManifest is secrets.yaml's text as it stood when the binary was built:
// the files the daemon reads from the town's config directory, one entry each.
// Nothing calls it yet; the render's fallback to it is gt-1m5sy4 (gt-fe2e9b).
//
//go:embed secrets.yaml
var SecretsManifest []byte
