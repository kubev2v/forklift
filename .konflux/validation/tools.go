//go:build tools

// Keeps the opa requirement in go.mod: this module has no other Go source, so
// `go mod tidy` (run by dependency bots) would otherwise drop every requirement.
package tools

import _ "github.com/open-policy-agent/opa"
