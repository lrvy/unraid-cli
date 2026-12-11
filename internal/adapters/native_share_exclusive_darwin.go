package adapters

import (
	"os"
	"syscall"
)

func readShareLocation(*os.Root, string) (string, error) { return "", syscall.ENOTSUP }
func verifyShareBacking(pool, share *os.Root, name, physical string) error {
	return sameShareMount(pool, share)
}
