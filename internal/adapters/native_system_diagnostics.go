package adapters

import (
	"archive/zip"
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

//go:embed native_system_diagnostics.sh
var diagnosticsNamespace string

func (n NativeSystem) Diagnostics(ctx context.Context) (Diagnostic, error) {
	temp, e := os.MkdirTemp(n.path("/tmp"), "unraid-agent-diagnostics-")
	if e != nil {
		return Diagnostic{}, e
	}
	defer os.RemoveAll(temp)
	output := filepath.Join(temp, "output")
	if e = os.Mkdir(output, 0700); e != nil {
		return Diagnostic{}, e
	}
	name := strings.ReplaceAll(disk.ID(), "-", "") + "-diagnostics-" + time.Now().UTC().Format("20060102-1504") + ".zip"
	path := filepath.Join(output, name)
	if e = os.WriteFile(filepath.Join(temp, "socket.filter"), diagnosticSocketFilter(), 0600); e != nil {
		return Diagnostic{}, e
	}
	// Do not fall back to running on the host: the upstream script reuses
	// fixed /tmp filenames, publishes to nginx and can start a plugin scan.
	args := []string{"--mount", "--ipc", "--pid", "--fork", "--kill-child=KILL", "--propagation", "private", "/bin/sh", "-c", diagnosticsNamespace, "unraid-agent-diagnostics", temp, name}
	const unshare = "/usr/bin/unshare"
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if n.tool != nil {
		_, e = n.tool.run(runCtx, unshare, args...)
	} else {
		cmd := exec.CommandContext(runCtx, unshare, args...)
		cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root", "LC_ALL=C"}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = time.Second
		e = cmd.Run()
	}
	if e != nil {
		return Diagnostic{}, fmt.Errorf("isolated diagnostic collection: %w", e)
	}
	b, e := systemFile(path, 64<<20)
	if e != nil {
		return Diagnostic{}, e
	}
	z, e := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if e != nil || len(z.File) == 0 {
		return Diagnostic{}, errTarget
	}
	release, e := systemFile(n.path("/etc/unraid-version"), 1024)
	if e != nil {
		return Diagnostic{}, e
	}
	version := parseINI(string(release))[""]["version"]
	found := false
	remaining := int64(256 << 20)
	for _, f := range z.File {
		if ctx.Err() != nil {
			return Diagnostic{}, ctx.Err()
		}
		if f.FileInfo().IsDir() {
			continue
		}
		if f.UncompressedSize64 > uint64(remaining) {
			return Diagnostic{}, errTarget
		}
		member, e := f.Open()
		if e != nil {
			return Diagnostic{}, e
		}
		var read int64
		if filepath.Base(f.Name) == "unraid-"+version+".txt" && osReleaseNumber.MatchString(version) {
			var content []byte
			content, e = io.ReadAll(io.LimitReader(member, 1<<20))
			read = int64(len(content))
			first, _, _ := strings.Cut(string(content), "\n")
			found = strings.TrimSpace(first) == version
		} else {
			read, e = io.Copy(io.Discard, io.LimitReader(member, remaining+1))
		}
		member.Close()
		if e != nil || read != int64(f.UncompressedSize64) {
			return Diagnostic{}, errTarget
		}
		remaining -= read
	}
	if !found {
		return Diagnostic{}, errTarget
	}
	return Diagnostic{Filename: "diagnostics.zip", Bytes: b}, nil
}
