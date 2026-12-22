// Package vmvalidation provides offline preflight and an injected qualification harness.
package vmvalidation

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/cancelio"
)

const (
	KernelNVR       = "kernel-7.3.0-65.fc46"
	CertFingerprint = "81b6f09f7be0746ca177e07fdc1503d44803dcf6e701b85c7777ba7f3dc017a4"
)

// Schedulers returns the schedulers included in the validation report.
func Schedulers() []string {
	return []string{"eevdf", "scx_bpfland", "scx_lavd", "scx_mavd", "scx_mlfq", "scx_nitosis"}
}

type Artifacts struct {
	Firmware        string `json:"firmware"`
	FirmwarePresent bool   `json:"firmware_present"`
	UKI             string `json:"uki"`
	UKIPresent      bool   `json:"uki_present"`
	QCOW2           string `json:"qcow2"`
	QCOW2Present    bool   `json:"qcow2_present"`
}
type Report struct {
	Status        string    `json:"status"`
	Errors        []string  `json:"errors"`
	EnvironmentOK bool      `json:"environment_ok"`
	Artifacts     Artifacts `json:"artifacts"`
	Kernel        string    `json:"pinned_kernel_nvr"`
	Fingerprint   string    `json:"expected_lab_cert_fingerprint"`
	Schedulers    []string  `json:"schedulers"`
}

func Preflight(root string, kvmExists, hypervisorExists bool) Report {
	a := Artifacts{
		Firmware: filepath.Join(root, "build", "firmware", "k8labs-cloudhv-secureboot.fd"),
		UKI:      filepath.Join(root, "build", "uki", "EFI", "BOOT", "BOOTX64.EFI"),
		QCOW2:    filepath.Join(root, "build", "k8labs-custom-kernel.qcow2"),
	}
	regular := func(p string) bool { i, e := os.Lstat(p); return e == nil && i.Mode().IsRegular() }
	a.FirmwarePresent = regular(a.Firmware)
	a.UKIPresent = regular(a.UKI)
	a.QCOW2Present = regular(a.QCOW2)

	r := Report{
		Status:        "PASS",
		Errors:        []string{},
		EnvironmentOK: kvmExists && hypervisorExists,
		Artifacts:     a,
		Kernel:        KernelNVR,
		Fingerprint:   CertFingerprint,
		Schedulers:    Schedulers(),
	}
	if !kvmExists {
		r.Errors = append(r.Errors, "KVM device missing: /dev/kvm")
	}

	if !hypervisorExists {
		r.Errors = append(r.Errors, "Cloud Hypervisor not found on PATH: cloud-hypervisor")
	}

	if !a.FirmwarePresent {
		r.Errors = append(r.Errors, "custom firmware artifact missing: build/firmware/k8labs-cloudhv-secureboot.fd")
	}

	if !a.UKIPresent {
		r.Errors = append(r.Errors, "signed UKI artifact missing: build/uki/EFI/BOOT/BOOTX64.EFI")
	}

	if !a.QCOW2Present {
		r.Errors = append(r.Errors, "custom QCOW2 image missing: build/k8labs-custom-kernel.qcow2")
	}

	if len(r.Errors) > 0 {
		r.Status = "FAIL"
	}

	return r
}

// Fence must establish exclusive ownership and isolated namespace guarantees.
type (
	Fence   interface{ Check(context.Context) error }
	Request struct {
		Binary, Firmware, Disk, Workspace, Nonce string
		Args                                     []string
	}
)

type ProcessResult struct {
	ExitCode int
	Serial   string
}
type (
	Runner func(context.Context, Request) (ProcessResult, error)
	Inputs struct {
		Binary, Firmware, RawDisk               string
		BinarySHA256, FirmwareSHA256, RawSHA256 string
		TempRoot                                string
		Fence                                   Fence
	}
)

func openInput(ctx context.Context, path, expected string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || len(expected) != 64 ||
		strings.ToLower(expected) != expected {
		return nil, errors.New("invalid pinned input")
	}

	return openPinnedInput(ctx, path, expected)
}

func openPinnedInput(ctx context.Context, path, expected string) (*os.File, error) {
	if _, err := hex.DecodeString(expected); err != nil {
		return nil, err
	}

	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}

	f := os.NewFile(uintptr(fd), path)

	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || stat.Nlink != 1 || info.Size() == 0 || info.Size() > 64<<30 {
		_ = f.Close()
		return nil, errors.New("input must be a bounded, single-link regular file")
	}

	return verifyPinnedInput(ctx, path, expected, f, info)
}

func verifyPinnedInput(ctx context.Context, path, expected string, f *os.File, info os.FileInfo) (*os.File, error) {
	var err error

	h := sha256.New()
	if _, err = io.Copy(h, cancelio.Reader(ctx, f)); err != nil || hex.EncodeToString(h.Sum(nil)) != expected {
		_ = f.Close()
		return nil, errors.New("pinned input digest mismatch")
	}

	after, e := f.Stat()

	current, pathErr := os.Lstat(path)
	if e != nil || pathErr != nil || !os.SameFile(info, after) || !os.SameFile(after, current) ||
		info.Size() != after.Size() ||
		!info.ModTime().Equal(after.ModTime()) {
		_ = f.Close()
		return nil, errors.New("pinned input changed while read")
	}

	if _, err = f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, err
	}

	return f, nil
}

// RunQualified only accepts injected, already-qualified process/fence adapters.
// A zero process exit alone never constitutes boot evidence.
func RunQualified(ctx context.Context, in Inputs, run Runner) (outcome ProcessResult, cleanupResult error) {
	var zero ProcessResult
	if err := validateQualifiedEnvironment(ctx, in, run); err != nil {
		return zero, err
	}

	binary, err := openInput(ctx, in.Binary, in.BinarySHA256)
	if err != nil {
		return zero, err
	}

	defer func() { cleanupResult = errors.Join(cleanupResult, binary.Close()) }()

	if err := validateExecutableBinary(binary); err != nil {
		return zero, err
	}

	firmware, err := openInput(ctx, in.Firmware, in.FirmwareSHA256)
	if err != nil {
		return zero, err
	}

	defer func() { cleanupResult = errors.Join(cleanupResult, firmware.Close()) }()

	raw, err := openInput(ctx, in.RawDisk, in.RawSHA256)
	if err != nil {
		return zero, err
	}

	defer func() { cleanupResult = errors.Join(cleanupResult, raw.Close()) }()

	if err := validateRawDisk(raw); err != nil {
		return zero, err
	}

	workspace, err := os.MkdirTemp(in.TempRoot, "vm-validation-")
	if err != nil {
		return zero, err
	}

	defer func() { cleanupResult = errors.Join(cleanupResult, os.RemoveAll(workspace)) }()

	binaryCopy, firmwareCopy, disk, err := stageQualificationInputs(ctx, workspace, binary, firmware, raw, in)
	if err != nil {
		return zero, err
	}

	return finishQualifiedRun(ctx, in, run, workspace, binaryCopy, firmwareCopy, disk)
}

func validateQualifiedEnvironment(ctx context.Context, in Inputs, run Runner) error {
	if err := validateQualificationInputs(ctx, in, run); err != nil {
		return err
	}

	resolved, err := filepath.EvalSymlinks(in.TempRoot)
	if err != nil || resolved != in.TempRoot {
		return errors.New("temporary root contains a link")
	}

	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return err
	}

	rel, err := filepath.Rel(tmp, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return errors.New("temporary root outside system temp")
	}

	return nil
}

func validateExecutableBinary(binary *os.File) error {
	binaryInfo, err := binary.Stat()
	if err != nil || binaryInfo.Mode().Perm()&0o111 == 0 {
		return errors.New("pinned binary is not executable")
	}

	return nil
}

func validateRawDisk(raw *os.File) error {
	info, err := raw.Stat()
	if err != nil || info.Size() == 0 || info.Size()%512 != 0 {
		return errors.New("invalid raw disk geometry")
	}

	var magic [4]byte
	if _, err = io.ReadFull(raw, magic[:]); err != nil {
		return err
	}

	if string(magic[:]) == "QFI\xfb" {
		return errors.New("QCOW2 is not a Cloud Hypervisor raw disk")
	}

	_, err = raw.Seek(0, io.SeekStart)

	return err
}

func stageQualificationInputs(
	ctx context.Context,
	workspace string,
	binary, firmware, raw *os.File,
	in Inputs,
) (binaryCopy, firmwareCopy, disk string, err error) {
	binaryCopy, err = stageQualifiedInput(ctx, workspace, binary, "cloud-hypervisor", in.BinarySHA256, 0o700)
	if err != nil {
		return "", "", "", err
	}

	firmwareCopy, err = stageQualifiedInput(ctx, workspace, firmware, "firmware.fd", in.FirmwareSHA256, 0o600)
	if err != nil {
		return "", "", "", err
	}

	disk, err = stageQualifiedInput(ctx, workspace, raw, "disk.raw", in.RawSHA256, 0o600)
	if err != nil {
		return "", "", "", err
	}

	return binaryCopy, firmwareCopy, disk, nil
}

func finishQualifiedRun(
	ctx context.Context,
	in Inputs,
	run Runner,
	workspace, binaryCopy, firmwareCopy, disk string,
) (ProcessResult, error) {
	if err := in.Fence.Check(ctx); err != nil {
		return ProcessResult{}, err
	}

	request, token, err := buildQualificationRequest(workspace, binaryCopy, firmwareCopy, disk)
	if err != nil {
		return ProcessResult{}, err
	}

	bounded, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	result, err := run(bounded, request)
	if err != nil {
		return result, err
	}

	return validateQualifiedResult(token, bounded, result)
}

func buildQualificationRequest(workspace, binaryCopy, firmwareCopy, disk string) (Request, string, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return Request{}, "", err
	}

	token := hex.EncodeToString(nonce[:])
	request := Request{
		Binary:    binaryCopy,
		Firmware:  firmwareCopy,
		Disk:      disk,
		Workspace: workspace,
		Nonce:     token,
		Args: []string{
			"--cpus",
			"boot=2",
			"--memory",
			"size=1024M",
			"--firmware",
			firmwareCopy,
			"--disk",
			"path=" + disk + ",image_type=raw",
		},
	}

	return request, token, nil
}

func stageQualifiedInput(
	ctx context.Context,
	workspace string,
	source *os.File,
	name, expected string,
	mode os.FileMode,
) (string, error) {
	path := filepath.Join(workspace, name)

	dst, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if e != nil {
		return "", e
	}

	h := sha256.New()

	_, e = io.Copy(io.MultiWriter(dst, h), cancelio.Reader(ctx, source))
	if e == nil {
		e = dst.Sync()
	}

	closeErr := dst.Close()
	if e == nil {
		e = closeErr
	}

	if e != nil {
		return "", e
	}

	if hex.EncodeToString(h.Sum(nil)) != expected {
		return "", errors.New("pinned input changed while copied")
	}

	return path, nil
}

func validateQualifiedResult(token string, bounded context.Context, result ProcessResult) (ProcessResult, error) {
	if bounded.Err() != nil {
		return result, bounded.Err()
	}

	if result.ExitCode != 0 {
		return result, fmt.Errorf("unexpected exit from Cloud Hypervisor with status %d", result.ExitCode)
	}

	if len(result.Serial) > 1<<20 {
		return result, errors.New("serial evidence too large")
	}

	witness := "K8LABS-BOOT-READY:" + token
	found := false

	for line := range strings.SplitSeq(result.Serial, "\n") {
		if strings.TrimSpace(line) == witness {
			found = true
		}
	}

	if !found {
		return result, errors.New("missing serial boot witness")
	}

	return result, nil
}

func validateQualificationInputs(ctx context.Context, in Inputs, run Runner) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("overall deadline required")
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if in.Fence == nil || run == nil {
		return errors.New("qualified fence and runner required")
	}

	if err := in.Fence.Check(ctx); err != nil {
		return err
	}

	if !filepath.IsAbs(in.TempRoot) || filepath.Clean(in.TempRoot) != in.TempRoot {
		return errors.New("invalid temporary root")
	}

	return nil
}
