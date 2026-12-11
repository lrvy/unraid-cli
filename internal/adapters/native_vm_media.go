package adapters

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

func (d managedVMXML) media(drive string) (string, error) {
	found := false
	file := ""
	for _, disk := range d.Disks {
		if disk.Target.Dev != drive {
			continue
		}
		if found || disk.Device != "cdrom" || disk.Source.Dev != "" {
			return "", errTarget
		}
		found = true
		file = disk.Source.File
	}
	if !found {
		return "", errTarget
	}
	return file, nil
}

func (n NativeVMs) mediaPath(in map[string]any) (string, string, error) {
	iso, ok := in["iso"].(string)
	if !ok {
		return "", "empty", nil
	}
	config, e := regular(n.vmPath("/boot/config/domain.cfg"))
	if e != nil {
		return "", "", e
	}
	dir := strings.TrimSuffix(parseINI(string(config))[""]["MEDIADIR"], "/")
	if !strings.HasPrefix(dir, "/mnt/") || filepath.Clean(dir) != dir || !safe(iso) || strings.ToLower(filepath.Ext(iso)) != ".iso" {
		return "", "", errTarget
	}
	path := filepath.Join(dir, iso)
	local := n.vmPath(path)
	real, e := filepath.EvalSymlinks(local)
	if e != nil || real != local {
		return "", "", errTarget
	}
	st, e := os.Lstat(local)
	if e != nil || !st.Mode().IsRegular() {
		return "", "", errTarget
	}
	stat := st.Sys().(*syscall.Stat_t)
	return path, fmt.Sprintf("%d:%d:%d:%d", stat.Dev, stat.Ino, st.Size(), st.ModTime().UnixNano()), nil
}

func (n NativeVMs) changeMedia(ctx context.Context, id string, in map[string]any) (Reference, error) {
	drive := in["drive"].(string)
	path, _, e := n.mediaPath(in)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	state, e := n.tool.run(ctx, virsh, "domstate", id)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	args := []string{"change-media", id, drive}
	if path == "" {
		args = append(args, "--eject")
	} else {
		args = append(args, path, "--update")
	}
	args = append(args, "--config")
	if state != "shut off" {
		args = append(args, "--live")
	}
	if _, e = n.tool.run(ctx, virsh, args...); e != nil {
		return Reference{}, e
	}
	values := map[string]string{"drive": drive, "state": state}
	read := func(prefix string, args ...string) error {
		d, _, e := n.readXML(ctx, id, args...)
		if e != nil {
			return e
		}
		actual, e := d.media(drive)
		if e != nil || actual != path {
			return errTarget
		}
		media := "ejected"
		if actual != "" {
			media = filepath.Base(actual)
		}
		values[prefix+"_media"] = media
		return nil
	}
	if e = read("saved", "--inactive"); e != nil {
		return Reference{}, e
	}
	if state != "shut off" {
		if e = read("live"); e != nil {
			return Reference{}, e
		}
	}
	return vmReceipt(id, values), nil
}

var vmLogUUID = regexp.MustCompile(`(?:^|[[:space:]])-uuid[[:space:]]+([0-9a-f-]{36})(?:[[:space:]]|$)`)

// QEMU logs are named by mutable domain names. Look for the latest command
// line's UUID before returning its subsequent diagnostics; skip command lines,
// their environment, and records belonging to earlier incarnations of that name.
func (n NativeVMs) Log(ctx context.Context, id string, tail int) (Fields, error) {
	if tail < 1 || tail > 1000 {
		return Fields{}, errTarget
	}
	if e := n.verifyDomain(ctx, id); e != nil {
		return Fields{}, e
	}
	name, e := n.tool.run(ctx, virsh, "domname", id)
	if e != nil || !safe(name) {
		return Fields{}, errTarget
	}
	p := n.vmPath("/var/log/libvirt/qemu/" + name + ".log")
	real, e := filepath.EvalSymlinks(p)
	if e != nil || real != p {
		return Fields{}, errTarget
	}
	file, e := os.Open(p)
	if e != nil {
		return Fields{}, e
	}
	defer file.Close()
	info, e := file.Stat()
	if e != nil || !info.Mode().IsRegular() {
		return Fields{}, errTarget
	}
	offset := max(int64(0), info.Size()-(2<<20))
	b, e := io.ReadAll(io.NewSectionReader(file, offset, info.Size()-offset))
	if e != nil {
		return Fields{}, e
	}
	var lines []string
	match, commandLine := false, false
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, ": starting up libvirt version:") {
			match = false
			lines = nil
			commandLine = true
		}
		if m := vmLogUUID.FindStringSubmatch(line); m != nil {
			match = m[1] == id
			lines = nil
			commandLine = strings.HasSuffix(strings.TrimSpace(line), "\\")
			continue
		}
		if commandLine {
			commandLine = strings.HasSuffix(strings.TrimSpace(line), "\\")
			continue
		}
		if match && line != "" {
			lines = append(lines, line)
		}
	}
	if !match {
		return Fields{}, errors.New("cannot attribute QEMU log to requested UUID")
	}
	if len(lines) > tail {
		lines = lines[len(lines)-tail:]
	}
	text := strings.Join(lines, "\n")
	trunc := len(text) > 128<<10
	if trunc {
		text = text[len(text)-(128<<10):]
	}
	return Fields{Values: map[string]string{"uuid": id, "text": text, "truncated": strconv.FormatBool(trunc)}}, nil
}
