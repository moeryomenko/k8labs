package lockfile

import (
	"errors"
	"strings"
	"testing"
)

func TestCanonicalComplexAndCustomMappingKeys(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "sequence key",
			input: "x_extra: {[a, b]: 1}\n",
			want:  "{\"x_extra\":{\"- a\\n- b\":1}}\n",
		},
		{
			name:  "mapping key preserves order",
			input: "x_extra: {{z: 1, a: 2}: value}\n",
			want:  "{\"x_extra\":{\"z: 1\\na: 2\":\"value\"}}\n",
		},
		{
			name:  "custom tagged string key",
			input: "x_extra: {!foo bar: 1}\n",
			want:  "{\"x_extra\":{\"!foo bar\":1}}\n",
		},
		{
			name:  "custom tagged numeric key",
			input: "x_extra: {!foo 5: 1}\n",
			want:  "{\"x_extra\":{\"!foo 5\":1}}\n",
		},
		{
			name:  "canonical key collision keeps last value",
			input: "x_extra: {\"1\": first, 1: second}\n",
			want:  "{\"x_extra\":{\"1\":\"second\"}}\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Canonical([]byte(tc.input))
			if err != nil {
				t.Fatal(err)
			}

			if string(got) != tc.want {
				t.Fatalf("Canonical = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCanonicalRejectsBOMInvalidUTF8AndTypedDuplicates(t *testing.T) {
	if _, err := Canonical([]byte("\xef\xbb\xbfschema_version: 2\n")); err == nil {
		t.Fatal("UTF-8 byte order mark accepted")
	}

	if _, err := Canonical([]byte("notes: \xff\n")); err == nil {
		t.Fatal("invalid UTF-8 accepted")
	}

	for _, input := range []string{
		"x_extra: {0x10: a, 16: b}\n",
		"x_extra: {\"1\": a, \"1\": b}\n",
	} {
		if _, err := Canonical([]byte(input)); err == nil {
			t.Fatalf("typed duplicate accepted: %s", input)
		}
	}
}

func TestValidateSchemaMappingKeysAndUnknownValues(t *testing.T) {
	topKey := operationalMinimalLock + "1: x\n"

	var schema *SchemaError
	if err := Validate([]byte(topKey)); !errors.As(err, &schema) {
		t.Fatalf("top-level non-string key error = %v", err)
	}

	nestedKey := strings.Replace(operationalMinimalLock, "fedora:\n", "fedora:\n  1: x\n", 1)
	if err := Validate([]byte(nestedKey)); !errors.As(err, &schema) {
		t.Fatalf("nested non-string key error = %v", err)
	}

	unknownValue := operationalMinimalLock + "x_extra:\n  1: a\n"
	if err := Validate([]byte(unknownValue)); err != nil {
		t.Fatalf("non-string key inside unknown value rejected: %v", err)
	}

	customTopKey := operationalMinimalLock + "!foo x: y\n"
	if err := Validate([]byte(customTopKey)); err != nil {
		t.Fatalf("custom tagged string key rejected: %v", err)
	}
}
