package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestDryRun(t *testing.T) {
	var out bytes.Buffer
	if err := run(&out); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), "synthetic null") {
		t.Fatal(out.String())
	}
}
