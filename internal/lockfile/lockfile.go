// Package lockfile canonicalizes lock documents for reproducible identity.
package lockfile

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"sigs.k8s.io/yaml"
)

func Canonical(raw []byte) ([]byte, error) {
	b, err := yaml.YAMLToJSONStrict(raw)
	if err != nil {
		return nil, err
	}

	var v any

	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()

	if err := dec.Decode(&v); err != nil {
		return nil, err
	}

	b, err = json.Marshal(v)
	if err != nil {
		return nil, err
	}

	return append(b, '\n'), nil
}

func Digest(raw []byte) (string, error) {
	b, err := Canonical(raw)
	if err != nil {
		return "", err
	}

	h := sha256.Sum256(b)

	return hex.EncodeToString(h[:]), nil
}
