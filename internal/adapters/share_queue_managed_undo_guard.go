package adapters

import (
	"encoding/json"
	"path/filepath"
)

func checkOrdinaryQueueUndo(row []byte) error {
	var item searchQueueRow
	if json.Unmarshal(row, &item) != nil || item.Action != 0 || item.Target != queuedMkdirLeaf {
		return nil
	}
	id := filepath.Base(filepath.Dir(item.Source))
	if mkdirUUID.MatchString(id) && item.Source == filepath.Join(nativeQueuedMkdir().anchors, id, "work") {
		// This namespace is created by the Agent, not by a user share.
		// Retiring one of its jobs also needs the recorded share grant and
		// stage cleanup, even if the current Agent has lost the job index.
		return errTarget
	}
	return nil
}
