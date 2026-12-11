package adapters

import (
	"bytes"
	"encoding/binary"
)

// setpriv accepts a file of Linux classic BPF sock_filter instructions. The
// agent targets Linux/amd64. Only netlink sockets are needed to inspect local
// kernel interfaces and routes. Do not permit IP or daemon sockets.
func diagnosticSocketFilter() []byte {
	const (
		loadWord     = 0x20
		equal        = 0x15
		atLeast      = 0x35
		ret          = 0x06
		auditAMD64   = 0xc000003e
		x32Bit       = 0x40000000
		socketAMD64  = 41
		ioUringSetup = 425
		netlink      = 16
		deny         = 0x00050000 | 1 // SECCOMP_RET_ERRNO | EPERM
		allow        = 0x7fff0000
	)
	type instruction struct {
		Code        uint16
		True, False uint8
		Value       uint32
	}
	program := []instruction{
		{loadWord, 0, 0, 4}, // seccomp_data.arch
		{equal, 1, 0, auditAMD64},
		{ret, 0, 0, deny},
		{loadWord, 0, 0, 0}, // seccomp_data.nr
		{atLeast, 0, 1, x32Bit},
		{ret, 0, 0, deny},
		{equal, 0, 1, ioUringSetup},
		{ret, 0, 0, deny},
		{equal, 1, 0, socketAMD64},
		{ret, 0, 0, allow},
		{loadWord, 0, 0, 16}, // socket domain (first argument)
		{equal, 1, 0, netlink},
		{ret, 0, 0, deny},
		{ret, 0, 0, allow},
	}
	var b bytes.Buffer
	_ = binary.Write(&b, binary.LittleEndian, program)
	return b.Bytes()
}
