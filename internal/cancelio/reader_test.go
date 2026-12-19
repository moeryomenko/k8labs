package cancelio

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestReaderChecksCancellationBetweenReads(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r := Reader(ctx, strings.NewReader("abc"))

	b := make([]byte, 1)
	if n, err := r.Read(b); n != 1 || err != nil || string(b) != "a" {
		t.Fatalf("first read: %d %q %v", n, b, err)
	}

	cancel()

	if n, err := r.Read(b); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %d %v", n, err)
	}
}

func TestReaderPassesThroughEOF(t *testing.T) {
	_, err := Reader(context.Background(), strings.NewReader("")).Read(make([]byte, 1))
	if !errors.Is(err, io.EOF) {
		t.Fatalf("read: %v", err)
	}
}
