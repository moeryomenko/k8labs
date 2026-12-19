//go:build linux

package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/moeryomenko/k8labs/internal/guest"
)

const configPath = "/etc/k8labs/guest.json"

type configuration struct {
	StateRoot string `json:"state_root"`
	CPUBinary string `json:"cpu_binary"`
	CPUHash   string `json:"cpu_sha256"`
}

func trusted(path string, dir, private bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}

	if info.Mode()&os.ModeSymlink != 0 || info.IsDir() != dir || !dir && !info.Mode().IsRegular() {
		return errors.New("untrusted guest path type")
	}

	if info.Mode().Perm()&0o022 != 0 || private && info.Mode().Perm()&0o077 != 0 {
		return errors.New("untrusted guest path permissions")
	}

	return checkGuestOwner(info)
}

func checkGuestOwner(info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)

	uid := os.Geteuid()
	if !ok || uid < 0 || uint64(uid) > uint64(^uint32(0)) {
		return errors.New("untrusted guest path owner")
	}

	if stat.Uid != 0 && stat.Uid != uint32(uid) {
		return errors.New("untrusted guest path owner")
	}

	return nil
}

func loadService(path string) (guest.CPUService, error) {
	var zero guest.CPUService
	if err := trusted(path, false, false); err != nil {
		return zero, err
	}

	f, err := os.Open(path)
	if err != nil {
		return zero, err
	}

	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil {
		return zero, err
	}

	if len(data) > 65536 {
		return zero, errors.New("guest configuration too large")
	}

	s, sErr := parseCPUService(data)
	if sErr != nil {
		return zero, sErr
	}

	s.Launch = func(token string) error {
		exe, err := os.Executable()
		if err != nil {
			return err
		}

		cmd := exec.Command(exe, "--monitor", token)
		cmd.Env = []string{}

		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return err
		}

		return cmd.Process.Release()
	}

	return s, nil
}

func parseCPUService(data []byte) (guest.CPUService, error) {
	var c configuration

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&c); err != nil {
		return guest.CPUService{}, err
	}

	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return guest.CPUService{}, errors.New("invalid trailing guest configuration")
	}

	if !filepath.IsAbs(c.StateRoot) || !filepath.IsAbs(c.CPUBinary) {
		return guest.CPUService{}, errors.New("guest paths must be absolute")
	}

	if err := trusted(c.StateRoot, true, true); err != nil {
		return guest.CPUService{}, err
	}

	if err := trusted(c.CPUBinary, false, false); err != nil {
		return guest.CPUService{}, err
	}

	digest, err := hex.DecodeString(c.CPUHash)
	if err != nil || len(digest) != 32 || hex.EncodeToString(digest) != c.CPUHash {
		return guest.CPUService{}, errors.New("invalid approved workload digest")
	}

	s := guest.CPUService{Root: c.StateRoot, Binary: c.CPUBinary, ApprovedDigest: c.CPUHash, Now: time.Now}

	return s, nil
}
