// Package lockfile canonicalizes lock documents for reproducible identity.
package lockfile

import (
	"crypto/sha256"
	"encoding/hex"
)

func Canonical(raw []byte) ([]byte, error) {
	return canonicalYAML(raw)
}

func Digest(raw []byte) (string, error) {
	b, err := Canonical(raw)
	if err != nil {
		return "", err
	}

	h := sha256.Sum256(b)

	return hex.EncodeToString(h[:]), nil
}
