package adapters

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestNextbootGenerationExchangesOnlyCompleteQueue(t *testing.T) {
	for _, scenario := range []string{"success", "no-exchange", "stock-write-before", "stock-write-both", "stale-selected"} {
		t.Run(scenario, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			stage := filepath.Join(root, "stage")
			out := filepath.Join(stage, "out")
			queue := filepath.Join(root, "plugins-nextboot")
			id := "demo"
			old := testPLG(id, "2", "https://example.org/demo.plg")
			next := testPLG(id, "3", "https://example.org/demo.plg")
			seed := func(dir, manifest, data string) {
				osFixtureWrite(t, filepath.Join(dir, "demo.plg"), manifest)
				osFixtureWrite(t, filepath.Join(dir, "demo/fixed"), data)
			}
			seed(queue, old, "old bytes")
			seed(out, next, "new bytes")
			osFixtureWrite(t, filepath.Join(queue, "sibling", "file"), "original sibling")
			v := nextbootInput{item: NextbootPlugin{ID: id}, queued: []byte(old), approved: []byte(next), queuedPayload: map[string]string{"demo/fixed": hash("old bytes")}, payload: map[string]string{"demo/fixed": hash("new bytes")}}
			if scenario == "stale-selected" {
				osFixtureWrite(t, filepath.Join(queue, "demo/fixed"), "later bytes")
			}
			read := func(dir, name string) string {
				t.Helper()
				b, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			}
			// Simulate the instant before and after the kernel exchange. Actual
			// renameat2 is exercised on the Linux guest by software-nextboot.sh.
			calls := 0
			exchange := func(a, b string) error {
				calls++
				if calls == 1 {
					if read(b, "demo.plg") != old || read(b, "demo/fixed") != "old bytes" || read(a, "demo.plg") != next || read(a, "demo/fixed") != "new bytes" {
						t.Fatal("split generation visible")
					}
					if scenario == "no-exchange" {
						return errors.New("filesystem declined exchange")
					}
					if scenario == "stock-write-before" || scenario == "stock-write-both" {
						osFixtureWrite(t, filepath.Join(b, "sibling/file"), "changed by stock writer")
					}
				}
				tmp := filepath.Join(root, "swap")
				if err = os.Rename(a, tmp); err != nil {
					t.Fatal(err)
				}
				if err = os.Rename(b, a); err != nil {
					t.Fatal(err)
				}
				if err = os.Rename(tmp, b); err != nil {
					t.Fatal(err)
				}
				if calls == 1 && scenario == "stock-write-both" {
					osFixtureWrite(t, filepath.Join(b, "sibling/file"), "changed after exchange")
				}
				return nil
			}
			keep, err := publishNextbootGeneration(stage, out, queue, v, exchange)
			switch scenario {
			case "success":
				if keep || err != nil || calls != 1 || read(queue, "sibling/file") != "original sibling" || read(queue, "demo.plg") != next || read(queue, "demo/fixed") != "new bytes" {
					t.Fatal(keep, err, calls)
				}
			case "no-exchange", "stale-selected":
				if keep || !errors.Is(err, ErrNotApplied) || read(queue, "demo.plg") != old || read(queue, "sibling/file") != "original sibling" {
					t.Fatal(keep, err)
				}
				if scenario == "stale-selected" && (calls != 0 || read(queue, "demo/fixed") != "later bytes") {
					t.Fatal("lost selected writer")
				}
			case "stock-write-before":
				if !keep || err == nil || calls != 2 || read(queue, "sibling/file") != "changed by stock writer" || read(queue, "demo.plg") != old {
					t.Fatal(keep, err, calls)
				}
			case "stock-write-both":
				if !keep || err == nil || calls != 1 || read(queue, "sibling/file") != "changed after exchange" || read(filepath.Join(stage, "nextboot-generation"), "sibling/file") != "changed by stock writer" {
					t.Fatal(keep, err, calls)
				}
			}
		})
	}
}
