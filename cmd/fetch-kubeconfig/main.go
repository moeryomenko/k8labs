// Command fetch-kubeconfig extracts and validates a kubeconfig Secret.
package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

func decodeOne(b []byte, target any) error {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(target); err != nil {
		return err
	}

	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("multiple YAML documents")
		}

		return err
	}

	return nil
}

func extract(b []byte) ([]byte, error) {
	if !utf8.Valid(b) {
		return nil, errors.New("manifest is not UTF-8")
	}

	var doc map[string]any
	if err := decodeOne(b, &doc); err != nil {
		return nil, fmt.Errorf("manifest is not a YAML mapping: %w", err)
	}

	payload, err := decodeSecretValue(doc)
	if err != nil {
		return nil, err
	}

	if !utf8.Valid(payload) || strings.TrimSpace(string(payload)) == "" {
		return nil, errors.New("decoded value is empty or not UTF-8")
	}

	var cfg map[string]any
	if err := decodeOne(payload, &cfg); err != nil {
		return nil, fmt.Errorf("decoded value is not a YAML mapping: %w", err)
	}

	if cfg == nil {
		return nil, errors.New("decoded value is not a YAML mapping")
	}

	if cfg["apiVersion"] != "v1" || cfg["kind"] != "Config" {
		return nil, errors.New("decoded value must be a v1 Config")
	}

	return []byte(strings.ReplaceAll(string(payload), "https://host.containers.internal:", "https://127.0.0.1:")), nil
}

func decodeSecretValue(doc map[string]any) ([]byte, error) {
	if doc == nil {
		return nil, errors.New("manifest is not a YAML mapping")
	}

	data, _ := doc["data"].(map[string]any)
	plain, _ := doc["stringData"].(map[string]any)
	a, hasA := data["value"]

	v, hasB := plain["value"]
	if hasA && hasB {
		return nil, errors.New("value present in both data and stringData")
	}

	var payload []byte

	switch {
	case hasA:
		text, ok := a.(string)
		if !ok {
			return nil, errors.New("data.value is not a string")
		}

		if strings.ContainsAny(text, " \t\r\n") {
			return nil, errors.New("data.value is not valid base64")
		}

		var err error

		payload, err = base64.StdEncoding.Strict().DecodeString(text)
		if err != nil {
			return nil, fmt.Errorf("data.value is not valid base64: %w", err)
		}
	case hasB:
		text, ok := v.(string)
		if !ok {
			return nil, errors.New("stringData.value is not a string")
		}

		payload = []byte(text)
	default:
		return nil, errors.New("secret carries no value key")
	}

	return payload, nil
}

func run(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: fetch-kubeconfig <secret-manifest.yaml>")
	}
	// #nosec G703 -- The caller supplies the exact secret file path to read.
	b, err := os.ReadFile(args[0])
	if err != nil {
		return err
	}

	out, err := extract(b)
	if err != nil {
		return err
	}

	_, err = os.Stdout.Write(out)

	return err
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "fetch-kubeconfig:", err)
		os.Exit(1)
	}
}
