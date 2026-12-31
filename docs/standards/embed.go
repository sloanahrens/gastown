// Package standards embeds the town standards so a landing review receives the
// canonical text it grades against.
package standards

import _ "embed"

// TestEngineering is docs/standards/test-engineering.md verbatim: the town test
// standard the landing policy block carries.
//
//go:embed test-engineering.md
var TestEngineering string
