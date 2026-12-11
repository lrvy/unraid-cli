package adapters

import (
	"bytes"
	"path/filepath"
	"testing"
)

func TestManagedMkdirOrdinaryUndoReservation(t *testing.T) {
	root := nativeQueuedMkdir().anchors
	id := "c0c30d62-e5df-4e19-b8ed-2617e3fbc28e"
	row := mkdirCanonicalRow(filepath.Join(root, id, "work"))
	for _, record := range [][]byte{row, append([]byte("   "), row...), bytes.ReplaceAll(row, []byte(`"Create directory"`), []byte(`"New folder"`))} {
		if checkOrdinaryQueueUndo(record) == nil {
			t.Fatal("ordinary undo accepted a job in Agent staging")
		}
	}
	for _, dir := range []string{"/mnt/user/photos/2026", "/mnt/user/.unraid-cli-mkdir/" + id + "/work", filepath.Join(root, "ordinary", "work")} {
		if err := checkOrdinaryQueueUndo(mkdirCanonicalRow(dir)); err != nil {
			t.Fatalf("ordinary undo for %s: %v", dir, err)
		}
	}
}
