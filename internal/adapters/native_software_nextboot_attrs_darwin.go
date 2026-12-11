package adapters

import "os"

// The Mac adapter tests use ordinary scratch files. The production Unraid
// implementation authenticates and preserves native filesystem attributes.
func nextbootAttrDigest(*os.File) (string, error) { return "", nil }
