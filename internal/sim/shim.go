package sim

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// WriteShim creates a shell command that logs one space-joined argument list per
// invocation, then runs the supplied shell body (e.g. "exit 7"). The log is
// intended for simple command assertions, not lossless argv serialization.
func WriteShim(t testing.TB, dir, name, body string) string {
	t.Helper()
	if !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." {
		t.Fatalf("invalid shim name %q", name)
	}
	path, err := filepath.Abs(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	logPath := "'" + strings.ReplaceAll(path+".calls", "'", `\''`) + "'"
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + logPath + " || exit 1\n" + body + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// Calls returns the recorded lines in invocation order, or nil for no calls.
func Calls(dir, name string) []string {
	b, err := os.ReadFile(filepath.Join(dir, name+".calls"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		panic(err)
	}
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func ResetCalls(dir, name string) {
	if err := os.Remove(filepath.Join(dir, name+".calls")); err != nil && !errors.Is(err, os.ErrNotExist) {
		panic(err)
	}
}
