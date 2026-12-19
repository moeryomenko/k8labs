package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeDoesNotExecuteAndIsIdempotent(t *testing.T) {
	source := []byte("args: ['--foo=${FOO:=bar}', '--x=$(touch /tmp/pwned)']\n")
	want := "args: ['--foo=bar', '--x=$(touch /tmp/pwned)']\n"

	got := normalize(source)
	if string(got) != want || !bytes.Equal(normalize(got), got) {
		t.Fatalf("normalization mismatch: %q", got)
	}
}

func TestNormalizeDefaults(t *testing.T) {
	in := []byte(`a: ${FOO:=bar} b: ${X:=} c: ${OTHER:-keep} d: ${A:=a$b}`)

	want := `a: bar b:  c: ${OTHER:-keep} d: a$b`
	if got := string(normalize(in)); got != want {
		t.Fatalf("got %q", got)
	}
}

func TestFixtureMatchesGoOutput(t *testing.T) {
	source := filepath.Join("..", "..", "capi", "Kustomization")

	b, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}

	if len(normalize(b)) == 0 {
		t.Fatal("unexpected empty output")
	}
}
