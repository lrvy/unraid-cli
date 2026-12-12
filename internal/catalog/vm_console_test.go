package catalog

import (
	"slices"
	"testing"
)

func TestVMConsoleWebUIHost(t *testing.T) {
	a, ok := Find("vm.console", "open")
	if !ok {
		t.Fatal("expected console action")
	}
	const id = "12345678-1111-2222-3333-444444444447"
	for _, host := range []string{"nas", "nas.example:443", "127.0.0.1:38080", "[::1]", "[2001:db8::7]:30443", "[::ffff:192.0.2.7]:65535"} {
		targets, err := a.Targets(M{"target": id, "webui_host": host})
		if err != nil || !slices.Equal(targets, []string{"vm:" + id}) {
			t.Errorf("valid WebGUI authority %q returned %v, %v", host, targets, err)
		}
	}
	for _, host := range []string{"2001:db8::7", "[12345::7]", "[1::2::3]", "[127.0.0.1]", "[::1]:", "[::1]:0", "[::1]:65536", "[fe80::1%25en0]", "nas:65536", "nas/path", "name@nas", "https://[::1]"} {
		if _, err := a.Targets(M{"target": id, "webui_host": host}); err == nil || ValidWebUIHost(host) {
			t.Errorf("accepted invalid WebGUI authority %q", host)
		}
	}
}
