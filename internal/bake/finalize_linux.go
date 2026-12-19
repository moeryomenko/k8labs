//go:build linux

package bake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/qcow"
)

// encodeRaw derives both digests while streaming the exact raw file through
// the deterministic QCOW2 encoder, checking the source identity afterwards.
func encodeRaw(ctx context.Context, raw string, dst io.Writer) (rawDigest, encodedDigest string, resultErr error) {
	f, info, err := openRegular(raw)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = f.Close() }()

	rawHash, encodedHash := sha256.New(), sha256.New()
	if err := qcow.Encode(ctx, io.TeeReader(f, rawHash), info.Size(), io.MultiWriter(dst, encodedHash)); err != nil {
		return "", "", err
	}

	if err := unchanged(f, info, raw); err != nil {
		return "", "", err
	}

	return hex.EncodeToString(rawHash.Sum(nil)), hex.EncodeToString(encodedHash.Sum(nil)), nil
}

func finalizeRaw(ctx context.Context, raw, output string) (rawDigest, encodedDigest string, resultErr error) {
	fd, err := unix.Open(output, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", "", err
	}

	f := os.NewFile(uintptr(fd), output)

	rawHash, expected, err := encodeRaw(ctx, raw, f)
	if err == nil {
		err = f.Sync()
	}

	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}

	if err != nil {
		return "", "", err
	}

	if err := syncDir(filepath.Dir(output)); err != nil {
		return "", "", err
	}

	observed, err := outputHash(ctx, output, false)
	if err != nil {
		return "", "", err
	}

	if observed != expected {
		return "", "", errors.New("encoded output differs from raw")
	}

	return rawHash, expected, nil
}
