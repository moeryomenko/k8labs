//go:build linux

package cluster

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestProcessRunner(t *testing.T) {
	const shell = "/bin/sh"

	r := ProcessRunner{Env: []string{"VALUE=explicit"}, OutputLimit: 64}
	opts := CommandOptions{Timeout: time.Second}

	out, err := r.Run(
		context.Background(),
		CommandSpec{Program: shell, Args: []string{"-c", "printf %s \"$VALUE\""}},
		opts,
	)
	if err != nil || out != "explicit" {
		t.Fatalf("output %q, error %v", out, err)
	}

	_, err = r.Run(
		context.Background(),
		CommandSpec{Program: shell, Args: []string{"-c", "echo failure >&2; exit 7"}},
		opts,
	)

	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 7 {
		t.Fatalf("exit: %v", err)
	}

	for _, spec := range []CommandSpec{{Program: "relative"}, {Program: "/missing/executable"}, {Program: shell, Args: []string{"-c", "printf 123456789"}}} {
		limited := ProcessRunner{OutputLimit: 4}

		_, err = limited.Run(context.Background(), spec, opts)
		if err == nil || errors.As(err, &exit) {
			t.Fatalf("infrastructure error for %v: %v", spec, err)
		}
	}

	_, err = r.Run(
		context.Background(),
		CommandSpec{Program: shell, Args: []string{"-c", "sleep 5"}},
		CommandOptions{Timeout: 10 * time.Millisecond},
	)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline: %v", err)
	}
}
