//go:build consolematrix

// Inject the per-run test CA on macOS without changing Keychain or CLI flags.
package main

import (
	"crypto/x509"
	"os"
)

func init() {
	p := x509.NewCertPool()
	b, e := os.ReadFile(os.Getenv("CONSOLE_MATRIX_CA"))
	if e != nil || !p.AppendCertsFromPEM(b) {
		panic("missing fresh matrix trust root")
	}
	x509.SetFallbackRoots(p)
}
