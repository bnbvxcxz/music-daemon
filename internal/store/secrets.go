package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
)

const secretPrefixV1 = "enc:v1:"

// ParseMasterKey normalizes a master key string (64-char hex, 32-byte base64,
// or arbitrary non-empty passphrase hashed via SHA-256) into a 32-byte AES-256 key.
func ParseMasterKey(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	if len(s) == 64 {
		if b, err := hex.DecodeString(s); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	sum := sha256.Sum256([]byte(s))
	return sum[:], nil
}

// EncryptSecret encrypts plaintext using AES-256-GCM when key is 32 bytes.
// Empty plaintext or nil/empty key returns plaintext unchanged.
func EncryptSecret(key []byte, plaintext string) (string, error) {
	if plaintext == "" || len(key) == 0 || strings.HasPrefix(plaintext, secretPrefixV1) {
		return plaintext, nil
	}
	if len(key) != 32 {
		return "", fmt.Errorf("invalid AES-256 key length %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("create cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("create gcm: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return secretPrefixV1 + base64.StdEncoding.EncodeToString(sealed), nil
}

// DecryptSecret decrypts an "enc:v1:" ciphertext using AES-256-GCM.
// Plaintext values without the "enc:v1:" prefix are returned as-is for migration compatibility.
func DecryptSecret(key []byte, stored string) (string, error) {
	if !strings.HasPrefix(stored, secretPrefixV1) {
		return stored, nil
	}
	if len(key) != 32 {
		return "", errors.New("encrypted secret requires 32-byte master key")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, secretPrefixV1))
	if err != nil {
		return "", fmt.Errorf("decode secret: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("create cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("create gcm: %w", err)
	}
	ns := gcm.NonceSize()
	if len(raw) < ns {
		return "", errors.New("ciphertext too short")
	}
	plain, err := gcm.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", fmt.Errorf("decrypt secret: %w", err)
	}
	return string(plain), nil
}
