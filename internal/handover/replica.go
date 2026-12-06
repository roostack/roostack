package handover

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// A server's replica of the lab's state (SPEC.md §10.1, "Promotion"): the
// controller's bundle as the lab is (Source.Replica), sealed with the
// recovery key, which is kept only on the controller, so a server holds
// its copy without being able to open it. The Owner opens it with the
// recovery key they wrote down, to run the lab from that server once the
// controller is gone for good. Whoever has the recovery key can already
// restore the whole lab from its backups, so a sealed replica gives them
// nothing more.
//
// AES-256-GCM, with a key derived from the recovery key by HKDF: the
// recovery key is 256 random bits (backup.NewRecoveryKey), so it needs no
// slow derivation (as internal/cloud's recovery identity).

// replicaMagic starts a sealed replica and is its format's version; it's
// also GCM's additional data.
const replicaMagic = "roostack-replica-v1\n"

// replicaInfo names the key's derivation; a new format would change it.
const replicaInfo = "roostack lab replica v1"

// MaxReplica is the most a sealed replica may be.
const MaxReplica = 512 << 20

// ErrReplicaKey: the replica didn't open with that key, which isn't the
// lab's recovery key (or the replica is damaged).
var ErrReplicaKey = errors.New("that isn't this lab's recovery key, or the copy of the lab is damaged")

func replicaAEAD(recoveryKey string) (cipher.AEAD, error) {
	key := strings.TrimSpace(recoveryKey)
	if key == "" {
		return nil, errors.New("no recovery key")
	}
	k, err := hkdf.Key(sha256.New, []byte(key), nil, replicaInfo, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// SealReplica seals a bundle with the recovery key.
func SealReplica(bundle []byte, recoveryKey string) ([]byte, error) {
	aead, err := replicaAEAD(recoveryKey)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(replicaMagic)+aead.NonceSize(), len(replicaMagic)+aead.NonceSize()+len(bundle)+aead.Overhead())
	copy(out, replicaMagic)
	nonce := out[len(replicaMagic):]
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return aead.Seal(out, nonce, bundle, []byte(replicaMagic)), nil
}

// OpenReplica opens a sealed replica with the recovery key, giving the
// bundle (Stage unpacks it).
func OpenReplica(sealed []byte, recoveryKey string) ([]byte, error) {
	aead, err := replicaAEAD(recoveryKey)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(sealed, []byte(replicaMagic)) || len(sealed) < len(replicaMagic)+aead.NonceSize()+aead.Overhead() {
		return nil, errors.New("this isn't a copy of the lab Roostack can read")
	}
	rest := sealed[len(replicaMagic):]
	bundle, err := aead.Open(nil, rest[:aead.NonceSize()], rest[aead.NonceSize():], []byte(replicaMagic))
	if err != nil {
		return nil, ErrReplicaKey
	}
	return bundle, nil
}

// MakeReplica makes a sealed replica of the lab's state, and the SHA-256
// of the bundle in it, which is the same as long as the lab's state is
// (no file times are kept), so the controller sends a new one only when
// something changed.
func MakeReplica(ctx context.Context, src Source, recoveryKey string) (sealed []byte, sum string, err error) {
	src.Replica = true
	var buf bytes.Buffer
	if err := Make(ctx, &buf, src); err != nil {
		return nil, "", err
	}
	if buf.Len() > MaxReplica {
		return nil, "", fmt.Errorf("the lab's state is %d MB, more than a copy may be", buf.Len()>>20)
	}
	h := sha256.Sum256(buf.Bytes())
	sealed, err = SealReplica(buf.Bytes(), recoveryKey)
	return sealed, hex.EncodeToString(h[:]), err
}
