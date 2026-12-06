package backup

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/fsutil"
)

// The controller's seal (SPEC.md §6.9, "Carrying on in another server's
// folder"). Each server backs up into a folder named after it, and a
// full-lab restore trusts a controller's backup only in its own folder:
// a node can write only in its own, so it can't leave a backup there
// claiming to be the controller (security review of 2026-10-16, M26).
// A server that replaced another carries on in the old server's folder,
// so its folder isn't named after it. The controller then seals its
// backups: a file in its state, naming the server and its folder, signed
// with a key derived from the recovery key, which only the controller
// and the person restoring have. A node can't make one.

// Seal names the folder a controller backs up in.
type Seal struct {
	Server string `json:"server"`
	Folder string `json:"folder"`
	MAC    string `json:"mac"`
}

// SealFile is where the controller keeps its seal, in its state so that
// it's in each of its backups.
func SealFile(paths config.Paths) string { return filepath.Join(paths.StateDir, "backup-seal.json") }

// sealMAC signs a server and its folder with the recovery key.
func sealMAC(recoveryKey, server, folder string) string {
	k := hmac.New(sha256.New, []byte(strings.TrimSpace(recoveryKey)))
	k.Write([]byte("roostack backup seal v1"))
	mac := hmac.New(sha256.New, k.Sum(nil))
	mac.Write([]byte(server + "\n" + folder))
	return hex.EncodeToString(mac.Sum(nil))
}

// MakeSeal seals a server's folder with the recovery key.
func MakeSeal(recoveryKey, server, folder string) Seal {
	return Seal{Server: server, Folder: folder, MAC: sealMAC(recoveryKey, server, folder)}
}

// Sealed reports whether data is a seal of server's folder made with the
// recovery key.
func Sealed(data []byte, recoveryKey, server, folder string) bool {
	var s Seal
	if json.Unmarshal(data, &s) != nil || s.Server != server || s.Folder != folder || s.MAC == "" {
		return false
	}
	return hmac.Equal([]byte(s.MAC), []byte(sealMAC(recoveryKey, server, folder)))
}

// WriteSeal keeps the controller's seal for its folder, with the recovery
// key in its key file, or removes it when the folder is its own, which
// needs none. Without a key file (no backups yet) there's nothing to seal.
func WriteSeal(paths config.Paths, server, folder string) error {
	if folder == "" || folder == server {
		if err := os.Remove(SealFile(paths)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	key, err := os.ReadFile(KeyFile(paths))
	if errors.Is(err, os.ErrNotExist) {
		// No backups yet, so nothing to seal: setting them up restarts
		// Roostack, which writes the seal as it starts.
		return nil
	}
	if err != nil {
		return err
	}
	data, err := json.Marshal(MakeSeal(string(key), server, folder))
	if err != nil {
		return err
	}
	return fsutil.WritePrivate(SealFile(paths), data)
}
