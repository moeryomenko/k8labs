// Package bundle validates Phase 8 model bundle envelopes without fitting a model.
package bundle

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Decode rejects duplicate keys, trailing documents and unbounded input.
func Decode(raw []byte) (map[string]any, error) {
	if len(raw) == 0 || len(raw) > 16<<20 || !utf8.Valid(raw) {
		return nil, errors.New("invalid bundle size or encoding")
	}
	if err := validSurrogates(raw); err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	value, err := decodeValue(d, 0)
	if err != nil {
		return nil, err
	}
	var extra any
	if err := d.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing JSON data")
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("bundle must be an object")
	}
	return object, nil
}

func validSurrogates(raw []byte) error {
	inString := false
	for i := 0; i < len(raw); i++ {
		if !inString {
			if raw[i] == '"' {
				inString = true
			}
			continue
		}
		if raw[i] == '"' {
			inString = false
			continue
		}
		if raw[i] != '\\' {
			continue
		}
		i++
		if i >= len(raw) {
			return errors.New("invalid JSON escape")
		}
		if raw[i] != 'u' {
			continue
		}
		if i+4 >= len(raw) {
			return errors.New("invalid unicode escape")
		}
		v, err := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		if err != nil {
			return errors.New("invalid unicode escape")
		}
		i += 4
		if v >= 0xdc00 && v <= 0xdfff {
			return errors.New("unpaired unicode surrogate")
		}
		if v >= 0xd800 && v <= 0xdbff {
			if err := validateSurrogatePair(raw, i); err != nil {
				return err
			}
			i += 6
		}
	}
	return nil
}

func validateSurrogatePair(raw []byte, i int) error {
	if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
		return errors.New("unpaired unicode surrogate")
	}
	low, err := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
	if err != nil || low < 0xdc00 || low > 0xdfff {
		return errors.New("unpaired unicode surrogate")
	}
	return nil
}

func decodeValue(d *json.Decoder, depth int) (any, error) {
	if depth > 64 {
		return nil, errors.New("JSON nesting too deep")
	}
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return token, nil
	}
	switch delim {
	case '{':
		object := map[string]any{}
		for d.More() {
			t, err := d.Token()
			if err != nil {
				return nil, err
			}
			key, ok := t.(string)
			if !ok {
				return nil, errors.New("invalid object key")
			}
			if _, exists := object[key]; exists {
				return nil, fmt.Errorf("duplicate key %q", key)
			}
			value, err := decodeValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			object[key] = value
		}
		if _, err := d.Token(); err != nil {
			return nil, err
		}
		return object, nil
	case '[':
		var array []any
		for d.More() {
			value, err := decodeValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			array = append(array, value)
		}
		if _, err := d.Token(); err != nil {
			return nil, err
		}
		return array, nil
	default:
		return nil, errors.New("invalid JSON delimiter")
	}
}

// CanonicalJSON uses the legacy sorted ASCII JSON encoding, including Python float formatting.
func CanonicalJSON(value any) ([]byte, error) {
	var out bytes.Buffer
	if err := writeCanonical(&out, value); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func writeCanonical(w *bytes.Buffer, value any) error {
	switch v := value.(type) {
	case nil:
		w.WriteString("null")
	case bool:
		if v {
			w.WriteString("true")
		} else {
			w.WriteString("false")
		}
	case string:
		writeString(w, v)
	case json.Number:
		text := v.String()
		if !strings.ContainsAny(text, ".eE") {
			integer, err := strconv.ParseInt(text, 10, 64)
			if err != nil {
				return errors.New("integer out of range")
			}
			w.WriteString(strconv.FormatInt(integer, 10))
			return nil
		}
		if err := writeCanonicalNumber(w, text); err != nil {
			return err
		}
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		w.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				w.WriteByte(',')
			}
			writeString(w, key)
			w.WriteByte(':')
			if err := writeCanonical(w, v[key]); err != nil {
				return err
			}
		}
		w.WriteByte('}')
	case []any:
		w.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				w.WriteByte(',')
			}
			if err := writeCanonical(w, item); err != nil {
				return err
			}
		}
		w.WriteByte(']')
	default:
		return fmt.Errorf("unsupported JSON value %T", value)
	}
	return nil
}

func writeCanonicalNumber(w *bytes.Buffer, text string) error {
	n, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsInf(n, 0) || math.IsNaN(n) {
		return errors.New("non-finite number")
	}
	formatted := strconv.FormatFloat(n, 'g', -1, 64)
	if n != 0 {
		scientific := strconv.FormatFloat(n, 'e', -1, 64)
		_, exponentText, _ := strings.Cut(scientific, "e")
		exponent, err := strconv.Atoi(exponentText)
		if err != nil {
			return err
		}
		if exponent >= -4 && exponent < 16 {
			formatted = strconv.FormatFloat(n, 'f', -1, 64)
		}
	}
	if !strings.ContainsAny(formatted, ".e") {
		formatted += ".0"
	}
	w.WriteString(formatted)
	return nil
}

func writeString(w *bytes.Buffer, value string) {
	w.WriteByte('"')
	for _, r := range value {
		writeEscapedRune(w, r)
	}
	w.WriteByte('"')
}

func writeEscapedRune(w *bytes.Buffer, r rune) {
	switch r {
	case '"', '\\':
		w.WriteByte('\\')
		w.WriteRune(r)
	case '\b':
		w.WriteString(`\b`)
	case '\f':
		w.WriteString(`\f`)
	case '\n':
		w.WriteString(`\n`)
	case '\r':
		w.WriteString(`\r`)
	case '\t':
		w.WriteString(`\t`)
	default:
		if r < 0x20 || r > 0x7e {
			if r <= 0xffff {
				fmt.Fprintf(w, `\u%04x`, r)
			} else {
				a, b := utf16.EncodeRune(r)
				fmt.Fprintf(w, `\u%04x\u%04x`, a, b)
			}
		} else {
			w.WriteRune(r)
		}
	}
}
