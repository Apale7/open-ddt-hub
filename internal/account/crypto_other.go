//go:build !windows

package account

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	appruntime "ddt-hub/internal/runtime"
)

const (
	vaultKeyFileName   = "vault.key"
	vaultCipherPrefix  = "gcmv1:"
	vaultAAD           = "ddt-hub-classic-credential-v1"
	vaultKeyByteLength = 32
)

var (
	vaultKeyMu     sync.Mutex
	vaultKeyCached []byte
	vaultKeyPath   string
)

func loadOrCreateVaultKey() ([]byte, error) {
	vaultKeyMu.Lock()
	defer vaultKeyMu.Unlock()

	keyPath := filepath.Join(appruntime.DefaultDataDir(), vaultKeyFileName)
	if len(vaultKeyCached) == vaultKeyByteLength && vaultKeyPath == keyPath {
		return vaultKeyCached, nil
	}

	if raw, err := os.ReadFile(keyPath); err == nil {
		trimmed := strings.TrimSpace(string(raw))
		if decoded, decErr := base64.StdEncoding.DecodeString(trimmed); decErr == nil && len(decoded) == vaultKeyByteLength {
			vaultKeyCached = decoded
			vaultKeyPath = keyPath
			return vaultKeyCached, nil
		}
		if len(raw) == vaultKeyByteLength {
			vaultKeyCached = raw
			vaultKeyPath = keyPath
			return vaultKeyCached, nil
		}
	}

	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		return nil, fmt.Errorf("create vault key dir: %w", err)
	}
	key := make([]byte, vaultKeyByteLength)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, fmt.Errorf("generate vault key: %w", err)
	}
	encoded := base64.StdEncoding.EncodeToString(key) + "\n"
	tmpPath := keyPath + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(encoded), 0o600); err != nil {
		return nil, fmt.Errorf("write temp vault key: %w", err)
	}
	if err := os.Rename(tmpPath, keyPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("install vault key: %w", err)
	}
	_ = os.Chmod(keyPath, 0o600)

	vaultKeyCached = key
	vaultKeyPath = keyPath
	return vaultKeyCached, nil
}

// ProtectSecret encrypts plaintext using AES-256-GCM bound to the local user's 0600 vault key.
func ProtectSecret(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	key, err := loadOrCreateVaultKey()
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("init cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("init gcm: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), []byte(vaultAAD))
	return vaultCipherPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// UnprotectSecret decrypts ciphertext produced by ProtectSecret on non-Windows platforms.
func UnprotectSecret(encoded string) (string, error) {
	if encoded == "" {
		return "", nil
	}
	if !strings.HasPrefix(encoded, vaultCipherPrefix) {
		return "", errors.New("unsupported or legacy non-macOS encrypted credential format")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(encoded, vaultCipherPrefix))
	if err != nil {
		return "", fmt.Errorf("decode encrypted credential: %w", err)
	}
	key, err := loadOrCreateVaultKey()
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("init cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("init gcm: %w", err)
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("truncated encrypted credential")
	}
	nonce := raw[:gcm.NonceSize()]
	ciphertext := raw[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ciphertext, []byte(vaultAAD))
	if err != nil {
		return "", fmt.Errorf("decrypt credential: %w", err)
	}
	out := string(plain)
	for i := range plain {
		plain[i] = 0
	}
	return out, nil
}
