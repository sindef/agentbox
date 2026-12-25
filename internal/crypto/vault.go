package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type Vault struct {
	aead cipher.AEAD
}

func Open(dataDir, envKey string) (*Vault, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	var key [32]byte
	if k := strings.TrimSpace(envKey); k != "" {
		if raw, err := hex.DecodeString(k); err == nil && len(raw) == 32 {
			copy(key[:], raw)
		} else {
			key = sha256.Sum256([]byte(k))
		}
	} else {
		path := filepath.Join(dataDir, "master.key")
		b, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			if _, err := io.ReadFull(rand.Reader, key[:]); err != nil {
				return nil, err
			}
			encoded := []byte(hex.EncodeToString(key[:]))
			if err := os.WriteFile(path, encoded, 0o600); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		} else {
			raw, err := hex.DecodeString(strings.TrimSpace(string(b)))
			if err != nil || len(raw) != 32 {
				return nil, errors.New("invalid master.key")
			}
			copy(key[:], raw)
		}
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Vault{aead: aead}, nil
}

func (v *Vault) Encrypt(plaintext []byte) ([]byte, error) {
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return v.aead.Seal(nonce, nonce, plaintext, nil), nil
}

func (v *Vault) Decrypt(ciphertext []byte) ([]byte, error) {
	ns := v.aead.NonceSize()
	if len(ciphertext) == 0 {
		return nil, nil
	}
	if len(ciphertext) < ns {
		return nil, errors.New("ciphertext too short")
	}
	return v.aead.Open(nil, ciphertext[:ns], ciphertext[ns:], nil)
}
