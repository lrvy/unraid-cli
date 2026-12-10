//go:build !linux || !amd64

package disk

import "errors"

func Exchange(a, b string) error { return errors.New("atomic directory exchange requires Linux amd64") }
