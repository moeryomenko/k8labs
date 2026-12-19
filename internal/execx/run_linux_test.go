//go:build linux

package execx

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestChild(t *testing.T) {
	if os.Getenv("EXECX_CHILD") != "yes" {
		return
	}

	if os.Getenv("EXECX_WAIT") == "yes" {
		time.Sleep(time.Second)
	}

	if _, err := os.Stdout.WriteString("abcdefgh"); err != nil {
		t.Fatal(err)
	}

	os.Exit(0)
}

func TestRunLimitsAndCancellation(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	req := Request{
		Path:        exe,
		Args:        []string{"-test.run=^TestChild$"},
		Env:         []string{"EXECX_CHILD=yes", "GORACE=atexit_sleep_ms=0"},
		OutputLimit: 4,
	}

	out, err := Run(ctx, req)
	if err == nil || string(out.Stdout) != "abcd" || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("out=%q err=%v", out.Stdout, err)
	}

	short, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()

	req.Env = append(req.Env, "EXECX_WAIT=yes")

	_, err = Run(short, req)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v", err)
	}
}
