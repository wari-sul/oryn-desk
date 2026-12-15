package pms

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

var ErrInvalidCipherKey = errors.New("pms: invalid credential cipher key")

type AESGCMCipher struct {
	gcm cipher.AEAD
}

var _ CredentialCipher = (*AESGCMCipher)(nil)

// NewAESGCMCipher accepts a 64 char hex key, a base64 encoded 32 byte key,
// or an exact 32 byte key string.
func NewAESGCMCipher(rawKey string) (*AESGCMCipher, error) {
	key, err := decodeCipherKey(rawKey)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidCipherKey, err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidCipherKey, err)
	}
	return &AESGCMCipher{gcm: gcm}, nil
}

func decodeCipherKey(rawKey string) ([]byte, error) {
	if rawKey == "" {
		return nil, fmt.Errorf("%w: empty key", ErrInvalidCipherKey)
	}
	if len(rawKey) == 32 {
		return []byte(rawKey), nil
	}
	key := strings.TrimSpace(rawKey)
	if key == "" {
		return nil, fmt.Errorf("%w: empty key", ErrInvalidCipherKey)
	}
	if len(key) == 64 {
		if decoded, err := hex.DecodeString(key); err == nil && len(decoded) == 32 {
			return decoded, nil
		}
	}
	if len(key) == 32 {
		return []byte(key), nil
	}
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if decoded, err := enc.DecodeString(key); err == nil && len(decoded) == 32 {
			return decoded, nil
		}
	}
	return nil, fmt.Errorf("%w: want 32 byte key (hex, base64, or raw)", ErrInvalidCipherKey)
}

func (c *AESGCMCipher) Encrypt(plaintext []byte) ([]byte, error) {
	if c == nil || c.gcm == nil {
		return nil, errors.New("pms: cipher not initialized")
	}
	nonce := make([]byte, c.gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return c.gcm.Seal(nonce, nonce, plaintext, nil), nil
}

func (c *AESGCMCipher) Decrypt(ciphertext []byte) ([]byte, error) {
	if c == nil || c.gcm == nil {
		return nil, errors.New("pms: cipher not initialized")
	}
	if len(ciphertext) < c.gcm.NonceSize() {
		return nil, errors.New("pms: ciphertext too short")
	}
	nonce := ciphertext[:c.gcm.NonceSize()]
	return c.gcm.Open(nil, nonce, ciphertext[c.gcm.NonceSize():], nil)
}
