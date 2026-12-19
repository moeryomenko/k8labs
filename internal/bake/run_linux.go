//go:build linux

package bake

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/execx"
)

type Runner func(context.Context, execx.Request) (execx.Result, error)

// DeviceLease must fence abandoned children and cover exclusive KVM access.
type (
	DeviceLease interface{ Check(context.Context) error }
	RunOptions  struct {
		Lease     DeviceLease
		Podman    string
		PodmanEnv []string
		Offline   bool
	}
)

type Outcome struct {
	Path, SHA256 string
	Reused       bool
}

type receipt struct {
	Plan         string `json:"plan"`
	RawSHA256    string `json:"raw_sha256"`
	OutputSHA256 string `json:"output_sha256"`
}

func (w Workspace) Run(ctx context.Context, o RunOptions, runner Runner) (outcome Outcome, result error) {
	var zero Outcome
	if _, ok := ctx.Deadline(); !ok {
		return zero, errors.New("bake requires an overall deadline")
	}
	if _, err := OpenWorkspace(ctx, w.path, w.plan); err != nil {
		return zero, err
	}
	lockPath := filepath.Join(w.path, ".bake.lock")
	fd, err := unix.Open(lockPath, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0o600)
	if err != nil {
		return zero, err
	}
	lock := os.NewFile(uintptr(fd), lockPath)
	defer func() { result = errors.Join(result, lock.Close()) }()
	lockInfo, err := lock.Stat()
	if err != nil {
		return zero, err
	}
	if err := validateBakeLock(fd, lockInfo); err != nil {
		return zero, err
	}
	if _, err = OpenWorkspace(ctx, w.path, w.plan); err != nil {
		return zero, err
	}
	output := filepath.Join(w.path, "build", "k8labs-base.qcow2")
	receiptPath := filepath.Join(w.path, ".receipt.json")
	if data, e := readSmall(receiptPath, 4096); e == nil {
		var rec receipt
		if json.Unmarshal(data, &rec) != nil || rec.Plan != w.plan.ID {
			return zero, errors.New("bake receipt invalid")
		}
		canonical, e := json.Marshal(rec)
		if e != nil || !bytes.Equal(canonical, data) {
			return zero, errors.New("invalid bake receipt encoding")
		}
		rawHash, encodedHash, e := encodeRaw(ctx, filepath.Join(w.path, "build", "working.raw"), io.Discard)
		if e != nil || rawHash != rec.RawSHA256 || encodedHash != rec.OutputSHA256 {
			return zero, errors.New("raw-to-qcow2 verification failed")
		}
		sum, e := outputHash(ctx, output, false)
		if e != nil || sum != encodedHash {
			return zero, errors.New("bake output changed")
		}
		confirmedRaw, e := fileHash(ctx, filepath.Join(w.path, "build", "working.raw"))
		if e != nil || confirmedRaw != rawHash {
			return zero, errors.New("bake raw changed")
		}
		confirmedReceipt, e := readSmall(receiptPath, 4096)
		if e != nil || !bytes.Equal(confirmedReceipt, data) {
			return zero, errors.New("bake receipt changed")
		}
		return Outcome{Path: output, SHA256: sum, Reused: true}, nil
	} else if !errors.Is(e, os.ErrNotExist) {
		return zero, e
	}
	if _, e := os.Lstat(output); !errors.Is(e, os.ErrNotExist) {
		return zero, errors.New("unverified bake output exists")
	}
	if o.Offline {
		return zero, errors.New("offline bake inputs do not include a verified output")
	}
	if o.Lease == nil {
		return zero, errors.New("exclusive device lease required")
	}
	if err := validateBakeRun(ctx, o, runner); err != nil {
		return zero, err
	}
	run := func(req execx.Request) (execx.Result, error) {
		bounded, cancel := context.WithTimeout(ctx, time.Hour)
		defer cancel()
		return runner(bounded, req)
	}
	probe, err := run(
		execx.Request{
			Path:        o.Podman,
			Args:        []string{commandImage, "inspect", "--format={{.Id}}", w.plan.Image},
			Env:         o.PodmanEnv,
			OutputLimit: 4096,
		},
	)
	if err != nil {
		return zero, err
	}
	actualID := strings.TrimSpace(string(probe.Stdout))
	if len(actualID) == 64 {
		actualID = "sha256:" + actualID
	}
	if actualID != w.plan.ImageID {
		return zero, errors.New("bake image identity mismatch")
	}
	if err = createJSON(filepath.Join(w.path, ".started.json"), struct {
		Plan string `json:"plan"`
	}{w.plan.ID}); err != nil {
		return zero, errors.New("bake attempt already started or uncertain")
	}
	build := filepath.Join(w.path, "build")
	// Packer modifies its raw disk in place; keep the independently approved
	// input unchanged and make an exclusive private working copy.
	raw := filepath.Join(build, "working.raw")
	input, inputInfo, err := openRegular(filepath.Join(build, "fedora-cloud-base.raw"))
	if err != nil {
		return zero, err
	}
	dst, err := os.OpenFile(raw, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return zero, errors.Join(err, input.Close())
	}
	_, err = copyContext(ctx, dst, input)
	if err == nil {
		err = unchanged(input, inputInfo, filepath.Join(build, "fedora-cloud-base.raw"))
	}
	err = errors.Join(err, input.Close())
	if err == nil {
		err = dst.Sync()
	}
	closeErr := dst.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return zero, err
	}
	workingHash, err := fileHash(ctx, raw)
	if err != nil {
		return zero, err
	}
	sourceHash, err := fileHash(ctx, filepath.Join(build, "fedora-cloud-base.raw"))
	if err != nil || workingHash != sourceHash {
		return zero, errors.New("private raw copy differs")
	}
	argv := []string{
		"run",
		"--rm",
		"--pull=never",
		"--device",
		"/dev/kvm",
		"--device",
		"/dev/net/tun",
		"--cap-add",
		"NET_ADMIN,NET_RAW",
		"--sysctl",
		"net.ipv4.ip_forward=1",
	}
	for _, name := range []string{"build", packerName, extensionsLabel} {
		argv = append(argv, "-v", filepath.Join(w.path, name)+":/src/"+name)
	}
	argv = append(
		argv,
		"-w",
		"/src/packer",
		w.plan.ImageID,
		packerName,
		"build",
		"-var-file="+w.plan.VarFile,
		"-var=cloud_image_path=../build/working.raw",
		"-only="+w.plan.Only,
		".",
	)
	if err := o.Lease.Check(ctx); err != nil {
		return zero, err
	}
	if _, err = run(execx.Request{Path: o.Podman, Args: argv, Dir: w.path, Env: o.PodmanEnv, OutputLimit: 1 << 20}); err != nil {
		return zero, err
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if _, err = OpenWorkspace(ctx, w.path, w.plan); err != nil {
		return zero, errors.New("staged inputs changed during bake")
	}
	if err := o.Lease.Check(ctx); err != nil {
		return zero, err
	}
	modifiedHash, err := fileHash(ctx, raw)
	if err != nil {
		return zero, err
	}
	if modifiedHash == workingHash {
		return zero, errors.New("packer left raw disk unchanged")
	}
	rawHash, sum, err := finalizeRaw(ctx, raw, output)
	if err != nil {
		return zero, fmt.Errorf("encode raw qcow2: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if rawHash != modifiedHash {
		return zero, errors.New("raw changed before encoding")
	}
	if _, err = OpenWorkspace(ctx, w.path, w.plan); err != nil {
		return zero, errors.New("staged inputs changed before receipt")
	}
	if err := o.Lease.Check(ctx); err != nil {
		return zero, err
	}
	verifyRaw, err := fileHash(ctx, raw)
	if err != nil || verifyRaw != rawHash {
		return zero, errors.New("raw changed before receipt")
	}
	verifyOutput, err := outputHash(ctx, output, false)
	if err != nil || verifyOutput != sum {
		return zero, errors.New("output changed before receipt")
	}
	rec := receipt{Plan: w.plan.ID, RawSHA256: rawHash, OutputSHA256: sum}
	if err := publishReceipt(receiptPath, rec); err != nil {
		return zero, err
	}
	return Outcome{Path: output, SHA256: sum}, nil
}

func validateBakeLock(fd int, lockInfo os.FileInfo) error {
	lockStat, ok := lockInfo.Sys().(*syscall.Stat_t)
	if !ok || !lockInfo.Mode().IsRegular() || lockStat.Nlink != 1 || lockInfo.Mode().Perm()&0o077 != 0 {
		return errors.New("invalid bake lock file")
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return err
	}
	return nil
}

func validateBakeRun(ctx context.Context, o RunOptions, runner Runner) error {
	if err := o.Lease.Check(ctx); err != nil {
		return err
	}
	if runner == nil || !filepath.IsAbs(o.Podman) {
		return errors.New("missing bounded bake tools")
	}
	for _, env := range o.PodmanEnv {
		key, _, ok := strings.Cut(env, "=")
		if !ok || (key != "HOME" && key != "XDG_RUNTIME_DIR" && key != "DBUS_SESSION_BUS_ADDRESS" && key != "PATH") {
			return errors.New("unsupported bake environment")
		}
	}
	return nil
}

func publishReceipt(path string, r receipt) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".receipt-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = f.Close(); _ = os.Remove(tmp) }()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if _, err = f.Write(b); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err = os.Link(tmp, path); err != nil {
		return fmt.Errorf("publish bake receipt: %w", err)
	}
	return syncDir(dir)
}

func outputHash(ctx context.Context, path string, syncFile bool) (string, error) {
	f, info, err := openRegular(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	if err := qcowHeader(f, info.Size()); err != nil {
		return "", err
	}
	if syncFile {
		if err := f.Sync(); err != nil {
			return "", err
		}
		if err := syncDir(filepath.Dir(path)); err != nil {
			return "", err
		}
	}
	hash := sha256.New()
	if _, err = copyContext(ctx, hash, f); err != nil {
		return "", err
	}
	if err := unchanged(f, info, path); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
