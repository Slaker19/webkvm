package backupstore

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMissingVolumeNeverCreatesLocalDestination(t *testing.T) {
	for _, uuid := range []string{"00000000-0000-0000-0000-000000000000", "../bad"} {
		path := filepath.Join(t.TempDir(), "target")
		tg := Target{Type: TargetLocal, Path: path, VolumeUUID: uuid}
		if d, err := tg.openOutput(path, t.TempDir()); err == nil {
			d.Close()
			t.Fatal("missing device accepted")
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("created destination without device")
		}
		if _, err := ListBackupsOnTarget(tg); err == nil {
			t.Fatal("missing mount treated as empty")
		}
	}
}
