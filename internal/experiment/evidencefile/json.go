package evidencefile

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"unicode/utf8"
)

// ReadJSON reads and validates a bounded regular JSON evidence file.
func ReadJSON(path string, limit int64) ([]byte, error) {
	raw, err := Read(path, limit)
	if err != nil {
		return nil, err
	}

	if err := ValidateJSON(raw, limit); err != nil {
		return nil, err
	}

	return raw, nil
}

// ValidateJSON rejects oversized, invalid UTF-8, nested duplicate keys and
// additional documents before a caller decodes an evidence payload.
func ValidateJSON(raw []byte, limit int64) error {
	if limit < 1 || int64(len(raw)) > limit || len(raw) == 0 || !utf8.Valid(raw) {
		return errors.New("invalid JSON evidence size or encoding")
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	if err := jsonValue(dec, 0); err != nil {
		return err
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("extra or malformed JSON document")
	}

	return nil
}

func jsonValue(dec *json.Decoder, depth int) error {
	if depth > 64 {
		return errors.New("JSON nesting too deep")
	}

	token, err := dec.Token()
	if err != nil {
		return err
	}

	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}

	return decodeContainer(dec, depth, delim)
}

func decodeContainer(dec *json.Decoder, depth int, delim json.Delim) error {
	switch delim {
	case '{':
		seen := map[string]bool{}

		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return err
			}

			name, ok := key.(string)
			if !ok || seen[name] {
				return errors.New("duplicate or invalid JSON key")
			}

			seen[name] = true

			if err := jsonValue(dec, depth+1); err != nil {
				return err
			}
		}
	case '[':
		for dec.More() {
			if err := jsonValue(dec, depth+1); err != nil {
				return err
			}
		}
	default:
		return errors.New("invalid JSON structure")
	}

	_, err := dec.Token()

	return err
}
