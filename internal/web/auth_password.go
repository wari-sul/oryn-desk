package web

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Argon2id parameters matching store.HashPassword.
const (
	passwordMemoryKiB   = 65536
	passwordTimeCost    = 1
	passwordParallelism = 4
	passwordSaltLen     = 16
	passwordKeyLen      = 32
	passwordVersion     = 19

	// Bounds for stored parameters, so a tampered hash cannot force huge allocations.
	maxMemoryKiB   = 262144
	maxTimeCost    = 10
	maxParallelism = 8
	minSaltLen     = 8
	maxSaltLen     = 64
	minKeyLen      = 16
	maxKeyLen      = 64
)

var errInvalidPasswordHash = errors.New("web: invalid password hash")

// HashPassword returns an argon2id PHC string (same format as store.HashPassword).
func HashPassword(password string) (string, error) {
	salt := make([]byte, passwordSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("web: hash password: %w", err)
	}
	h := argon2.IDKey([]byte(password), salt, passwordTimeCost, passwordMemoryKiB, passwordParallelism, passwordKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		passwordVersion, passwordMemoryKiB, passwordTimeCost, passwordParallelism,
		base64.RawURLEncoding.EncodeToString(salt),
		base64.RawURLEncoding.EncodeToString(h)), nil
}

// VerifyPassword checks password against an argon2id PHC string.
// It accepts both raw URL-safe and raw standard base64 for salt and hash.
func VerifyPassword(password, encodedHash string) (bool, error) {
	memory, timeCost, parallelism, salt, expected, err := parsePasswordHash(encodedHash)
	if err != nil {
		return false, err
	}
	actual := argon2.IDKey([]byte(password), salt, timeCost, memory, parallelism, uint32(len(expected)))
	return subtle.ConstantTimeCompare(actual, expected) == 1, nil
}

func parsePasswordHash(encodedHash string) (uint32, uint32, uint8, []byte, []byte, error) {
	parts := strings.Split(encodedHash, "$")
	if len(parts) < 5 || parts[0] != "" || parts[1] != "argon2id" {
		return 0, 0, 0, nil, nil, errInvalidPasswordHash
	}
	salt, err := decodePasswordPart(parts[len(parts)-2])
	if err != nil {
		return 0, 0, 0, nil, nil, errInvalidPasswordHash
	}
	expected, err := decodePasswordPart(parts[len(parts)-1])
	if err != nil {
		return 0, 0, 0, nil, nil, errInvalidPasswordHash
	}
	if int64(len(salt)) < minSaltLen || int64(len(salt)) > maxSaltLen ||
		int64(len(expected)) < minKeyLen || int64(len(expected)) > maxKeyLen {
		return 0, 0, 0, nil, nil, errInvalidPasswordHash
	}

	var memory, timeCost, parallelism uint64
	version := uint64(passwordVersion)
	seenVersion := false
	for _, part := range parts[2 : len(parts)-2] {
		switch {
		case strings.HasPrefix(part, "v="):
			v, err := strconv.ParseUint(strings.TrimPrefix(part, "v="), 10, 32)
			if err != nil {
				return 0, 0, 0, nil, nil, errInvalidPasswordHash
			}
			version, seenVersion = v, true
		case strings.Contains(part, "="):
			for _, kv := range strings.Split(part, ",") {
				key, value, ok := strings.Cut(kv, "=")
				if !ok {
					return 0, 0, 0, nil, nil, errInvalidPasswordHash
				}
				n, err := strconv.ParseUint(value, 10, 64)
				if err != nil {
					return 0, 0, 0, nil, nil, errInvalidPasswordHash
				}
				switch key {
				case "m":
					memory = n
				case "t":
					timeCost = n
				case "p":
					parallelism = n
				default:
					return 0, 0, 0, nil, nil, errInvalidPasswordHash
				}
			}
		default:
			return 0, 0, 0, nil, nil, errInvalidPasswordHash
		}
	}
	if seenVersion && version != passwordVersion {
		return 0, 0, 0, nil, nil, errInvalidPasswordHash
	}
	if memory < 8*parallelism || memory > maxMemoryKiB ||
		timeCost < 1 || timeCost > maxTimeCost ||
		parallelism < 1 || parallelism > maxParallelism {
		return 0, 0, 0, nil, nil, errInvalidPasswordHash
	}
	return uint32(memory), uint32(timeCost), uint8(parallelism), salt, expected, nil
}

func decodePasswordPart(s string) ([]byte, error) {
	if s == "" {
		return nil, errInvalidPasswordHash
	}
	for _, enc := range []*base64.Encoding{
		base64.RawURLEncoding, base64.RawStdEncoding,
		base64.URLEncoding, base64.StdEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, errInvalidPasswordHash
}
