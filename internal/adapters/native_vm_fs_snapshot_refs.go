package adapters

import (
	"encoding/xml"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Libvirt host paths also occur outside disk/source, for example NVRAM,
// kernel/initrd, a file-backed serial port or a log. Inspect each definition
// returned by libvirt. The image/backing chain observer owns disk/source/file.
func (n NativeVMs) fsSnapshotExtraRefs(raw, id, liveDir string) error {
	type element struct {
		name string
		text strings.Builder
	}
	var stack []*element
	dec := xml.NewDecoder(strings.NewReader(raw))
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) && len(stack) == 0 {
			return nil
		}
		if err != nil {
			return errTarget
		}
		switch el := tok.(type) {
		case xml.StartElement:
			diskSource := len(stack) == 3 && stack[0].name == "domain" && stack[1].name == "devices" && stack[2].name == "disk" && el.Name.Local == "source"
			stack = append(stack, &element{name: el.Name.Local})
			for _, attr := range el.Attr {
				if diskSource && attr.Name.Space == "" && attr.Name.Local == "file" {
					continue
				}
				if err = n.checkVMSnapshotPath(attr.Value, id, liveDir); err != nil {
					return err
				}
			}
		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].text.Write(el)
			}
		case xml.EndElement:
			if len(stack) == 0 {
				return errTarget
			}
			if err = n.checkVMSnapshotPath(stack[len(stack)-1].text.String(), id, liveDir); err != nil {
				return err
			}
			stack = stack[:len(stack)-1]
		}
	}
}

func (n NativeVMs) checkVMSnapshotPath(value, id, liveDir string) error {
	path := strings.TrimSpace(value)
	if strings.HasPrefix(path, "file:") {
		u, err := url.Parse(path)
		if err != nil || u.Host != "" && u.Host != "localhost" || !filepath.IsAbs(u.Path) {
			return errTarget
		}
		path = u.Path
	}
	if !filepath.IsAbs(path) {
		return nil
	}
	if strings.ContainsRune(path, '\x00') || filepath.Clean(path) != path {
		// In particular, lexically cleaning link/../... can resolve to a
		// different file than the kernel's symlink-aware component walk.
		return errTarget
	}
	if overlapsVMSnapshotPath(path, id, liveDir) {
		return errTarget
	}

	// A not-yet-created log can be under an existing link. Resolve the
	// deepest existing ancestor rather than treating ENOENT as disjoint.
	local := n.vmPath(path)
	base := local
	for {
		if _, err := os.Lstat(base); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return errTarget
		}
		parent := filepath.Dir(base)
		if base == parent {
			return errTarget
		}
		base = parent
	}
	real, err := filepath.EvalSymlinks(base)
	if err != nil {
		return errTarget
	}
	suffix, err := filepath.Rel(base, local)
	if err != nil {
		return errTarget
	}
	real = filepath.Join(real, suffix)
	if n.root != "" {
		relative, err := filepath.Rel(n.root, real)
		if err != nil || !filepath.IsLocal(relative) {
			return errTarget
		}
		real = filepath.Join("/", relative)
	}
	if overlapsVMSnapshotPath(real, id, liveDir) {
		return errTarget
	}
	return nil
}

func overlapsVMSnapshotPath(path, id, liveDir string) bool {
	if fsSnapshotSidePath(path, id) {
		return true
	}
	overlap := func(a, b string) bool {
		return a == b || a == "/" || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
	}
	if overlap(path, liveDir) {
		return true
	}
	// A physical pool and the user share may name one file with different
	// inode numbers. Normalize the first mount component for scope checks.
	relative := func(p string) string {
		if !strings.HasPrefix(p, "/mnt/") {
			return p
		}
		_, rest, _ := strings.Cut(strings.TrimPrefix(p, "/mnt/"), "/")
		return filepath.Join("/mnt/user", rest)
	}
	return overlap(relative(path), relative(liveDir))
}
