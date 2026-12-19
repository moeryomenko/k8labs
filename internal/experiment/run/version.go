package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/moeryomenko/k8labs/internal/release"
)

type boundedOutput struct {
	buf      bytes.Buffer
	overflow bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	n := len(p)

	remaining := max(65536-b.buf.Len(), 0)
	if len(p) > remaining {
		b.overflow = true
		p = p[:remaining]
	}

	_, _ = b.buf.Write(p)

	return n, nil
}

// CheckSuiteRelease runs a bounded, descriptor-free version query before an
// attempt is created or any measurement is dispatched.
func CheckSuiteRelease(ctx context.Context, suitePath string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, suitePath, "--version")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second

	cmd.Env = make([]string, 0, len(os.Environ()))
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "K8LABS_") {
			cmd.Env = append(cmd.Env, entry)
		}
	}

	var output boundedOutput

	cmd.Stdout = &output

	cmd.Stderr = &output
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("suite version query failed: %w", err)
	}

	if output.overflow {
		return errors.New("suite version response too large")
	}

	var peer release.Manifest

	decoder := json.NewDecoder(bytes.NewReader(output.buf.Bytes()))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&peer); err != nil {
		return fmt.Errorf("invalid suite release: %w", err)
	}

	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("trailing suite release data")
	}

	if err := release.Verify(peer); err != nil {
		return fmt.Errorf("suite release: %w", err)
	}

	return nil
}
