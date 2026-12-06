package backup

import (
	"os"
	"testing"

	"roostack.cloud/roostack/internal/config"
)

// The seal is written with the key file's recovery key, skipped while
// there are no backups yet, and removed when the folder is the server's own.
func TestWriteSeal(t *testing.T) {
	paths := config.Paths{StateDir: t.TempDir()}
	if err := WriteSeal(paths, "n-2", "n-1"); err != nil {
		t.Fatalf("without backups: %v", err)
	}
	if _, err := os.Stat(SealFile(paths)); !os.IsNotExist(err) {
		t.Error("a seal without a key")
	}
	os.WriteFile(KeyFile(paths), []byte("the recovery key\n"), 0o600)
	if err := WriteSeal(paths, "n-2", "n-1"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(SealFile(paths))
	if !Sealed(data, "the recovery key", "n-2", "n-1") {
		t.Errorf("seal: %s", data)
	}
	if err := WriteSeal(paths, "n-2", "n-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(SealFile(paths)); !os.IsNotExist(err) {
		t.Error("the seal stayed for the server's own folder")
	}
}
