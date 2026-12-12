package adapters

import (
	"context"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

// The C tables produced by kbd contain all 256 keycodes, including those
// above 127 omitted by its compact bkeymap format. Its text tables identify
// which entries a sparse layout actually specifies.
var consoleMapArray = regexp.MustCompile(`(?s)unsigned short ([A-Za-z0-9_]+)\[NR_KEYS\]\s*=\s*\{([^}]*)\}`)
var consoleMapOrder = regexp.MustCompile(`(?s)\*key_maps\[MAX_NR_KEYMAPS\]\s*=\s*\{([^}]*)\}`)

type vtKey struct {
	table, index uint8
	value        uint16
}

func compiledConsoleKeys(nativeTables, assignments string) ([]vtKey, error) {
	order := consoleMapOrder.FindStringSubmatch(nativeTables)
	if len(order) != 2 {
		return nil, errTarget
	}
	arrayNames := strings.FieldsFunc(order[1], func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' })
	tables := make(map[string][]uint16)
	for _, m := range consoleMapArray.FindAllStringSubmatch(nativeTables, -1) {
		fields := strings.FieldsFunc(m[2], func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' })
		if len(fields) != 256 {
			return nil, errTarget
		}
		values := make([]uint16, len(fields))
		for i, field := range fields {
			value, err := strconv.ParseUint(field, 0, 16)
			if err != nil {
				return nil, errTarget
			}
			// kbd's C tables use the kernel's internal U() representation.
			values[i] = uint16(value) ^ 0xf000
		}
		tables[m[1]] = values
	}
	modifiers := map[string]int{"plain": 0, "shift": 1, "altgr": 2, "control": 4, "alt": 8, "shiftl": 16, "shiftr": 32, "ctrll": 64, "ctrlr": 128}
	var keys []vtKey
	for line := range strings.SplitSeq(assignments, "\n") {
		left, _, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		fields := strings.Fields(left)
		if len(fields) < 2 || fields[len(fields)-2] != "keycode" {
			continue
		}
		table := 0
		for _, modifier := range fields[:len(fields)-2] {
			bit, ok := modifiers[modifier]
			if !ok {
				return nil, errTarget
			}
			table |= bit
		}
		index, err := strconv.ParseUint(fields[len(fields)-1], 10, 8)
		if err != nil || table >= len(arrayNames) {
			return nil, errTarget
		}
		values, ok := tables[arrayNames[table]]
		if !ok {
			return nil, errTarget
		}
		keys = append(keys, vtKey{uint8(table), uint8(index), values[index]})
	}
	if len(keys) == 0 {
		return nil, errTarget
	}
	return keys, nil
}

func (n NativeSystem) compiledKeyboard(ctx context.Context, layout string) ([]vtKey, error) {
	// kbd reads KDGKBMODE during application but skips it in dump modes.
	// Compile in the same mode so non-ASCII bindings have the same encoding.
	f, err := openVT(n.path("/dev/tty0"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var mode int32
	if _, _, eno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), 0x4b44, uintptr(unsafe.Pointer(&mode))); eno != 0 {
		return nil, eno
	}
	encoding := "--ascii"
	if mode == 3 { // K_UNICODE
		encoding = "--unicode"
	}
	tables, err := n.tool.run(ctx, "/usr/bin/loadkeys", "-q", "-C", "/dev/tty0", encoding, "--mktable", layout)
	if err != nil {
		return nil, err
	}
	assignments, err := n.tool.run(ctx, "/usr/bin/loadkeys", "-q", "-C", "/dev/tty0", encoding, "--tkeymap=8", layout)
	if err != nil {
		return nil, err
	}
	return compiledConsoleKeys(tables, assignments)
}

func openVT(path string) (*os.File, error) {
	if runtime.GOOS != "linux" {
		return nil, errTarget
	}
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOCTTY, 0)
}

func verifyConsoleKeys(path string, keys []vtKey) error {
	f, err := openVT(path)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, key := range keys {
		observed := vtKey{table: key.table, index: key.index}
		// KDGKBENT reads one configured translation entry, never the input stream.
		_, _, eno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), 0x4b46, uintptr(unsafe.Pointer(&observed)))
		if eno != 0 {
			return eno
		}
		if observed.value != key.value {
			return errTarget
		}
	}
	return nil
}
