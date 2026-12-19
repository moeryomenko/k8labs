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
	if reuse, reused, err := runWarmBake(ctx, w, output, receiptPath); err != nil || reused {
		return reuse, err
	}

	return runNewBake(ctx, w, o, runner, output, receiptPath)
}

func runWarmBake(ctx context.Context, w Workspace, output, receiptPath string) (Outcome, bool, error) {
	if data, e := readSmall(receiptPath, 4096); e == nil {
		sum, err := verifyWarmReceipt(ctx, w, output, receiptPath, data)
		if err != nil {
			return Outcome{}, false, err
		}

		return Outcome{Path: output, SHA256: sum, Reused: true}, true, nil
	} else if !errors.Is(e, os.ErrNotExist) {
		return Outcome{}, false, e
	}

	if _, e := os.Lstat(output); !errors.Is(e, os.ErrNotExist) {
		return Outcome{}, false, errors.New("unverified bake output exists")
	}

	return Outcome{}, false, nil
}

func verifyWarmReceipt(ctx context.Context, w Workspace, output, receiptPath string, data []byte) (string, error) {
	rec, err := parseReceiptData(data, w.plan.ID)
	if err != nil {
		return "", err
	}

	rawHash, encodedHash, err := verifyWarmRaw(ctx, w, rec)
	if err != nil {
		return "", err
	}

	sum, err := verifyWarmOutput(ctx, output, encodedHash)
	if err != nil {
		return "", err
	}

	if err := verifyWarmConfirmedFiles(ctx, w, receiptPath, data, rawHash); err != nil {
		return "", err
	}

	return sum, nil
}

func parseReceiptData(data []byte, planID string) (receipt, error) {
	var rec receipt
	if json.Unmarshal(data, &rec) != nil || rec.Plan != planID {
		return receipt{}, errors.New("bake receipt invalid")
	}

	canonical, e := json.Marshal(rec)
	if e != nil || !bytes.Equal(canonical, data) {
		return receipt{}, errors.New("invalid bake receipt encoding")
	}

	return rec, nil
}

func verifyWarmRaw(ctx context.Context, w Workspace, rec receipt) (rawHash, encodedHash string, err error) {
	rawHash, encodedHash, e := encodeRaw(ctx, filepath.Join(w.path, "build", "working.raw"), io.Discard)
	if e != nil || rawHash != rec.RawSHA256 || encodedHash != rec.OutputSHA256 {
		return "", "", errors.New("raw-to-qcow2 verification failed")
	}

	return rawHash, encodedHash, nil
}

func verifyWarmOutput(ctx context.Context, output, encodedHash string) (string, error) {
	sum, e := outputHash(ctx, output, false)
	if e != nil || sum != encodedHash {
		return "", errors.New("bake output changed")
	}

	return sum, nil
}

func verifyWarmConfirmedFiles(ctx context.Context, w Workspace, receiptPath string, data []byte, rawHash string) error {
	confirmedRaw, e := fileHash(ctx, filepath.Join(w.path, "build", "working.raw"))
	if e != nil || confirmedRaw != rawHash {
		return errors.New("bake raw changed")
	}

	confirmedReceipt, e := readSmall(receiptPath, 4096)
	if e != nil || !bytes.Equal(confirmedReceipt, data) {
		return errors.New("bake receipt changed")
	}

	return nil
}

func runNewBake(
	ctx context.Context,
	w Workspace,
	o RunOptions,
	runner Runner,
	output, receiptPath string,
) (Outcome, error) {
	if o.Offline {
		return Outcome{}, errors.New("offline bake inputs do not include a verified output")
	}

	if o.Lease == nil {
		return Outcome{}, errors.New("exclusive device lease required")
	}

	if err := validateBakeRun(ctx, o, runner); err != nil {
		return Outcome{}, err
	}

	run := bakeRunner(ctx, runner)
	if err := probeBakeImage(ctx, w.plan, o, run); err != nil {
		return Outcome{}, err
	}

	if err := createJSON(filepath.Join(w.path, ".started.json"), struct {
		Plan string `json:"plan"`
	}{w.plan.ID}); err != nil {
		return Outcome{}, errors.New("bake attempt already started or uncertain")
	}

	build := filepath.Join(w.path, "build")
	raw := filepath.Join(build, "working.raw")

	workingHash, err := prepareWorkingRaw(ctx, build, raw)
	if err != nil {
		return Outcome{}, err
	}

	args := bakeRunArgs(w.path, w.plan)

	if err := o.Lease.Check(ctx); err != nil {
		return Outcome{}, err
	}

	if _, err = run(execx.Request{Path: o.Podman, Args: args, Dir: w.path, Env: o.PodmanEnv, OutputLimit: 1 << 20}); err != nil {
		return Outcome{}, err
	}

	return completeNewBake(ctx, w, o, raw, output, receiptPath, workingHash)
}

func bakeRunner(ctx context.Context, runner Runner) func(execx.Request) (execx.Result, error) {
	return func(req execx.Request) (execx.Result, error) {
		bounded, cancel := context.WithTimeout(ctx, time.Hour)
		defer cancel()

		return runner(bounded, req)
	}
}

func probeBakeImage(
	ctx context.Context,
	plan Plan,
	o RunOptions,
	run func(execx.Request) (execx.Result, error),
) error {
	probe, err := run(
		execx.Request{
			Path:        o.Podman,
			Args:        []string{commandImage, "inspect", "--format={{.Id}}", plan.Image},
			Env:         o.PodmanEnv,
			OutputLimit: 4096,
		},
	)
	if err != nil {
		return err
	}

	actualID := strings.TrimSpace(string(probe.Stdout))
	if len(actualID) == 64 {
		actualID = "sha256:" + actualID
	}

	if actualID != plan.ImageID {
		return errors.New("bake image identity mismatch")
	}

	return nil
}

func prepareWorkingRaw(ctx context.Context, build, raw string) (string, error) {
	if err := copyWorkingRaw(ctx, build, raw); err != nil {
		return "", err
	}

	return confirmWorkingRaw(ctx, build, raw)
}

func copyWorkingRaw(ctx context.Context, build, raw string) error {
	sourcePath := filepath.Join(build, "fedora-cloud-base.raw")
	// Packer modifies its raw disk in place; keep the independently approved
	// input unchanged and make an exclusive private working copy.
	input, inputInfo, err := openRegular(sourcePath)
	if err != nil {
		return err
	}

	dst, err := os.OpenFile(raw, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return errors.Join(err, input.Close())
	}

	_, err = copyContext(ctx, dst, input)
	if err == nil {
		err = unchanged(input, inputInfo, sourcePath)
	}

	err = errors.Join(err, input.Close())
	if err == nil {
		err = dst.Sync()
	}

	closeErr := dst.Close()
	if err == nil {
		err = closeErr
	}

	return err
}

func confirmWorkingRaw(ctx context.Context, build, raw string) (string, error) {
	workingHash, err := fileHash(ctx, raw)
	if err != nil {
		return "", err
	}

	sourceHash, err := fileHash(ctx, filepath.Join(build, "fedora-cloud-base.raw"))
	if err != nil || workingHash != sourceHash {
		return "", errors.New("private raw copy differs")
	}

	return workingHash, nil
}

func bakeRunArgs(root string, plan Plan) []string {
	argv := make([]string, 0, 26)

	argv = append(
		argv,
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
	)
	for _, name := range []string{"build", packerName, extensionsLabel} {
		argv = append(argv, "-v", filepath.Join(root, name)+":/src/"+name)
	}

	argv = append(
		argv,
		"-w",
		"/src/packer",
		plan.ImageID,
		packerName,
		"build",
		"-var-file="+plan.VarFile,
		"-var=cloud_image_path=../build/working.raw",
		"-only="+plan.Only,
		".",
	)

	return argv
}

func completeNewBake(
	ctx context.Context,
	w Workspace,
	o RunOptions,
	raw, output, receiptPath, workingHash string,
) (Outcome, error) {
	modifiedHash, err := checkPackeredRaw(ctx, w, o, raw, workingHash)
	if err != nil {
		return Outcome{}, err
	}

	rawHash, sum, err := finalizeBakeRaw(ctx, raw, output, modifiedHash)
	if err != nil {
		return Outcome{}, err
	}

	if err := verifyFinalBake(ctx, w, o, raw, output, receiptPath, rawHash, sum); err != nil {
		return Outcome{}, err
	}

	return Outcome{Path: output, SHA256: sum}, nil
}

func checkPackeredRaw(ctx context.Context, w Workspace, o RunOptions, raw, workingHash string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	if _, err := OpenWorkspace(ctx, w.path, w.plan); err != nil {
		return "", errors.New("staged inputs changed during bake")
	}

	if err := o.Lease.Check(ctx); err != nil {
		return "", err
	}

	modifiedHash, err := fileHash(ctx, raw)
	if err != nil {
		return "", err
	}

	if modifiedHash == workingHash {
		return "", errors.New("packer left raw disk unchanged")
	}

	return modifiedHash, nil
}

func finalizeBakeRaw(ctx context.Context, raw, output, modifiedHash string) (rawHash, sum string, err error) {
	rawHash, sum, err = finalizeRaw(ctx, raw, output)
	if err != nil {
		return "", "", fmt.Errorf("encode raw qcow2: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return "", "", err
	}

	if rawHash != modifiedHash {
		return "", "", errors.New("raw changed before encoding")
	}

	return rawHash, sum, nil
}

func verifyFinalBake(
	ctx context.Context,
	w Workspace,
	o RunOptions,
	raw, output, receiptPath, rawHash, sum string,
) error {
	if _, err := OpenWorkspace(ctx, w.path, w.plan); err != nil {
		return errors.New("staged inputs changed before receipt")
	}

	if err := o.Lease.Check(ctx); err != nil {
		return err
	}

	verifyRaw, err := fileHash(ctx, raw)
	if err != nil || verifyRaw != rawHash {
		return errors.New("raw changed before receipt")
	}

	verifyOutput, err := outputHash(ctx, output, false)
	if err != nil || verifyOutput != sum {
		return errors.New("output changed before receipt")
	}

	rec := receipt{Plan: w.plan.ID, RawSHA256: rawHash, OutputSHA256: sum}

	return publishReceipt(receiptPath, rec)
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
