package main

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestExtract(t *testing.T) {
	payload := "apiVersion: v1\nkind: Config\nserver: https://host.containers.internal:6443\n"

	enc := base64.StdEncoding.EncodeToString([]byte(payload))
	for _, tc := range []struct {
		name, input string
		valid       bool
	}{{"base64", "data:\n  value: " + enc, true}, {"plaintext", "stringData:\n  value: |\n    apiVersion: v1\n    kind: Config\n", true}, {"ambiguous", "data:\n  value: " + enc + "\nstringData:\n  value: bad\n", false}, {"bad base64", "data:\n  value: 'bad !'\n", false}, {"wrong kind", "stringData:\n  value: 'kind: Pod'\n", false}, {"empty", "data:\n  value: ''\n", false}} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := extract([]byte(tc.input))
			if (err == nil) != tc.valid {
				t.Fatalf("error=%v", err)
			}

			if tc.name == "base64" && !strings.Contains(string(out), "https://127.0.0.1:6443") {
				t.Fatal(string(out))
			}
		})
	}
}

func TestRejectsMultipleYAMLDocuments(t *testing.T) {
	payload := "apiVersion: v1\nkind: Config\n---\napiVersion: v1\nkind: Config\n"

	secret := "data:\n  value: " + base64.StdEncoding.EncodeToString([]byte(payload)) + "\n"
	if _, err := extract([]byte(secret)); err == nil {
		t.Fatal("multiple kubeconfigs accepted")
	}

	if _, err := extract([]byte("stringData:\n  value: 'apiVersion: v1'\n---\nkind: Secret\n")); err == nil {
		t.Fatal("multiple manifests accepted")
	}
}
