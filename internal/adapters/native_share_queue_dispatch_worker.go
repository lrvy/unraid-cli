package adapters

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Identify the platform's Nchan script actually running under the packaged
// PHP interpreter. A marker in /var/run/nchan.pid alone can be stale.
func nativeSearchWorker() (string, error) {
	const script = "/usr/local/emhttp/plugins/dynamix/nchan/file_manager"
	expected, err := os.Stat(script)
	if err != nil {
		return "", err
	}
	php, err := os.Stat("/usr/bin/php")
	if err != nil {
		return "", err
	}
	files, err := os.ReadDir("/proc")
	if err != nil {
		return "", err
	}
	found := ""
	for _, ent := range files {
		if _, err := strconv.ParseUint(ent.Name(), 10, 32); err != nil || !ent.IsDir() {
			continue
		}
		proc := filepath.Join("/proc", ent.Name())
		st, err := os.Stat(proc)
		if err != nil || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			continue
		}
		exe, err := os.Stat(filepath.Join(proc, "exe"))
		if err != nil || !os.SameFile(exe, php) {
			continue
		}
		args, err := os.ReadFile(filepath.Join(proc, "cmdline"))
		if err != nil {
			continue
		}
		parts := bytes.Split(bytes.TrimSuffix(args, []byte{0}), []byte{0})
		if len(parts) != 2 && (len(parts) != 3 || string(parts[1]) != "-q") {
			continue
		}
		path := string(parts[len(parts)-1])
		if path != script && path != "/usr/local/emhttp/webGui/nchan/file_manager" {
			continue
		}
		file, err := os.Stat(path)
		if err != nil || !os.SameFile(file, expected) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(proc, "stat"))
		if err != nil {
			continue
		}
		end := strings.LastIndexByte(string(b), ')')
		if end < 0 {
			continue
		}
		fields := strings.Fields(string(b[end+1:]))
		if len(fields) < 20 || fields[0] == "Z" {
			continue
		}
		if found != "" {
			return "", errors.New("multiple native file-manager workers")
		}
		found = storageDigest([]string{ent.Name(), fields[19]})
	}
	if found != "" {
		return found, nil
	}
	return "", errors.New("native file-manager search worker is unavailable")
}
