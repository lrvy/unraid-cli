package adapters

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestNativeConsoleBlankRequiresKernelReadback(t *testing.T) {
	for _, tc := range []struct{ blank, seconds string }{{"default", "900"}, {"disabled", "0"}, {"30", "1800"}} {
		t.Run(tc.blank, func(t *testing.T) {
			n := systemFixture(t)
			n.tool = func(context.Context, string, ...string) (string, error) { return "", nil }
			input := map[string]string{"screen_blank": tc.blank}
			update := func() error { return n.consoleUpdate(t.Context(), input, input, nil) }
			sysfs := n.path("/sys/module/kernel/parameters/consoleblank")
			systemFixtureFile(t, sysfs, "77\n")
			if err := update(); err == nil {
				t.Fatal("accepted unmodified kernel timer")
			}
			systemFixtureFile(t, sysfs, tc.seconds+"\n")
			if err := update(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestNativeConsoleKeyMapCompiler(t *testing.T) {
	values := strings.Repeat("0xf200,", 200) + "0xf02b," + strings.Repeat("0xf200,", 55)
	source := fmt.Sprintf("unsigned short shifted[NR_KEYS] = {%s}; unsigned short *key_maps[MAX_NR_KEYMAPS] = {0, shifted, 0};", values)
	assignments := "keymaps 1\nshift keycode 200 = plus\nshift keycode 201 = VoidSymbol\n"
	keys, err := compiledConsoleKeys(source, assignments)
	if err != nil || len(keys) != 2 || keys[0] != (vtKey{1, 200, 0x2b}) || keys[1] != (vtKey{1, 201, 0x200}) {
		t.Fatalf("parsed %#v, %v", keys, err)
	}
	for _, bad := range []string{"keymaps 1", "weird keycode 200 = plus", "plain keycode 7 = Escape", "shift keycode 256 = plus"} {
		if _, err := compiledConsoleKeys(source, bad); err == nil {
			t.Error("accepted", bad)
		}
	}
}
