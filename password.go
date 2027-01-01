package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const (
	passwordMemory      = 32 * 1024 // KiB, independent of video segment cache.
	passwordIterations  = 2
	passwordParallelism = 1
	passwordSaltBytes   = 16
	passwordHashBytes   = 32
	maxPasswordBytes    = 1024
)

type passwordParameters struct {
	memory, iterations uint32
	parallelism        uint8
	salt, hash         []byte
}

func validateNewPassword(password []byte) error {
	if len(password) > maxPasswordBytes || !utf8.Valid(password) || utf8.RuneCount(password) < 12 {
		return errors.New("password must contain at least 12 characters and at most 1024 UTF-8 bytes")
	}
	for _, b := range password {
		if b < 0x20 || b == 0x7f {
			return errors.New("password must not contain control characters")
		}
	}
	return nil
}

func hashPassword(password []byte) (string, error) {
	if err := validateNewPassword(password); err != nil {
		return "", err
	}
	salt := make([]byte, passwordSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", errors.New("could not obtain password salt randomness")
	}
	derived := argon2.IDKey(password, salt, passwordIterations, passwordMemory, passwordParallelism, passwordHashBytes)
	defer clear(derived)
	return encodePasswordHash(salt, derived), nil
}

func encodePasswordHash(salt, derived []byte) string {
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, passwordMemory, passwordIterations, passwordParallelism,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(derived))
}

// Parse before deriving anything: invalid database parameters must never cause
// unbounded allocations or expensive attacker-chosen password work factors.
func parsePasswordHash(encoded string) (passwordParameters, error) {
	var result passwordParameters
	bad := errors.New("unsupported or invalid Argon2id password hash")
	if len(encoded) > 256 {
		return result, bad
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v=19" {
		return result, bad
	}
	parameters := strings.Split(parts[3], ",")
	if len(parameters) != 3 {
		return result, bad
	}
	values := make([]uint64, 3)
	for i, prefix := range []string{"m=", "t=", "p="} {
		if !strings.HasPrefix(parameters[i], prefix) {
			return result, bad
		}
		n, err := strconv.ParseUint(strings.TrimPrefix(parameters[i], prefix), 10, 32)
		if err != nil || parameters[i] != prefix+strconv.FormatUint(n, 10) {
			return result, bad
		}
		values[i] = n
	}
	if values[0] < 19*1024 || values[0] > 64*1024 || values[1] < 2 || values[1] > 4 || values[2] < 1 || values[2] > 4 {
		return result, bad
	}
	result.memory, result.iterations, result.parallelism = uint32(values[0]), uint32(values[1]), uint8(values[2])
	var err error
	result.salt, err = base64.RawStdEncoding.Strict().DecodeString(parts[4])
	if err != nil || len(result.salt) != passwordSaltBytes || base64.RawStdEncoding.EncodeToString(result.salt) != parts[4] {
		return passwordParameters{}, bad
	}
	result.hash, err = base64.RawStdEncoding.Strict().DecodeString(parts[5])
	if err != nil || len(result.hash) != passwordHashBytes || base64.RawStdEncoding.EncodeToString(result.hash) != parts[5] {
		return passwordParameters{}, bad
	}
	return result, nil
}

func verifyPassword(encoded string, password []byte) bool {
	if len(password) == 0 || len(password) > maxPasswordBytes || !utf8.Valid(password) {
		return false
	}
	parameters, err := parsePasswordHash(encoded)
	if err != nil {
		return false
	}
	derived := argon2.IDKey(password, parameters.salt, parameters.iterations, parameters.memory, parameters.parallelism, passwordHashBytes)
	defer clear(derived)
	return subtle.ConstantTimeCompare(derived, parameters.hash) == 1
}
