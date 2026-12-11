package adapters

import "os"

// The stock PHP writer runs on Linux. Darwin scratch tests exercise the
// descriptor-addressed exchange, directory lock and generation checks.
func guardIgnoredWriter(*os.File) (func() bool, error) { return func() bool { return true }, nil }
