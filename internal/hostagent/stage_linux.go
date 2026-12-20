//go:build linux

// Package hostagent stages explicitly approved artifacts without host services.
package hostagent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/agent"
)

type (
	Image struct{ Name, Source, SHA256 string }
	Input struct {
		Images                         []Image
		FirmwareSource, FirmwareSHA256 string
	}
)

type (
	Fence interface{ Check(context.Context) error }
	Paths struct{ State, Images, Firmware, VMs, Manifest string }
)

func validDigest(value string) bool {
	b, e := hex.DecodeString(value)
	return e == nil && len(b) == 32 && hex.EncodeToString(b) == value
}

func copyApproved(ctx context.Context, source, dest, want string) error {
	if !filepath.IsAbs(source) || filepath.Clean(source) != source || !validDigest(want) {
		return errors.New("invalid approved artifact")
	}

	fd, err := unix.Open(source, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}

	f := os.NewFile(uintptr(fd), source)
	defer func() { _ = f.Close() }()

	before, err := f.Stat()
	if err != nil {
		return err
	}

	if err := validateApprovedSource(before); err != nil {
		return err
	}

	return copyApprovedInput(ctx, dest, want, f, before)
}

func validateApprovedSource(before os.FileInfo) error {
	stat, ok := before.Sys().(*syscall.Stat_t)
	if !before.Mode().IsRegular() || !ok || stat.Nlink != 1 || before.Size() <= 0 || before.Size() > 64<<30 {
		return errors.New("artifact must be a bounded single-link regular file")
	}

	return nil
}

func copyApprovedInput(ctx context.Context, dest, want string, f *os.File, before os.FileInfo) error {
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}

	actual, err := copyApprovedContents(ctx, f, out)
	if err == nil {
		err = out.Truncate(before.Size())
	}

	err = finalizeApprovedCopy(err, f, before, out)
	if err == nil && actual != want {
		err = errors.New("approved artifact digest mismatch")
	}

	return err
}

func copyApprovedContents(ctx context.Context, source, dest *os.File) (string, error) {
	h := sha256.New()
	buf := make([]byte, 128*1024)
	zeros := make([]byte, len(buf))

	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}

		n, readErr := source.Read(buf)
		if n > 0 {
			var err error

			_, _ = h.Write(buf[:n])

			if bytes.Equal(buf[:n], zeros[:n]) {
				_, err = dest.Seek(int64(n), io.SeekCurrent)
			} else {
				_, err = dest.Write(buf[:n])
			}

			if err != nil {
				return "", err
			}
		}

		if readErr == io.EOF {
			return hex.EncodeToString(h.Sum(nil)), nil
		}

		if readErr != nil {
			return "", readErr
		}
	}
}

func finalizeApprovedCopy(err error, f *os.File, before os.FileInfo, out *os.File) error {
	if err == nil {
		err = out.Sync()
	}

	ce := out.Close()
	if err == nil {
		err = ce
	}

	after, e := f.Stat()
	if err == nil && (e != nil || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime())) {
		err = errors.New("artifact changed while copied")
	}

	return err
}

func validateQCOW(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	var header [72]byte
	if _, err = io.ReadFull(f, header[:]); err != nil {
		return errors.New("truncated qcow2 header")
	}

	version := binary.BigEndian.Uint32(header[4:8])
	if string(header[:4]) != "QFI\xfb" || (version != 2 && version != 3) || binary.BigEndian.Uint64(header[8:16]) != 0 ||
		binary.BigEndian.Uint32(header[16:20]) != 0 {
		return errors.New("unsupported qcow2 or backing file")
	}

	return nil
}

// Stage writes a new private state tree only under an explicit caller-owned
// root. It never replaces existing state and requires an external fencing lease.
func Stage(ctx context.Context, root string, in Input, fence Fence) (Paths, error) {
	var zero Paths
	if err := validateStageRequest(ctx, root, in, fence); err != nil {
		return zero, err
	}

	if err := validateStagingRoot(root, in); err != nil {
		return zero, err
	}

	stage, err := os.MkdirTemp(root, ".stage-")
	if err != nil {
		return zero, err
	}

	defer func() { _ = os.RemoveAll(stage) }()

	if err := createStageLayout(stage); err != nil {
		return zero, err
	}

	state := filepath.Join(root, "state")
	if err := populateStage(ctx, stage, state, in); err != nil {
		return zero, err
	}

	if err := syncStageDirectories(stage); err != nil {
		return zero, err
	}

	if err := commitStagedRoot(ctx, root, stage, state, fence); err != nil {
		return zero, err
	}

	if err := agent.VerifyStaged(ctx, state); err != nil {
		return zero, fmt.Errorf("published state verification: %w", err)
	}

	return Paths{
		State:    state,
		Images:   filepath.Join(state, "images"),
		Firmware: filepath.Join(state, "firmware"),
		VMs:      filepath.Join(state, "vms"),
		Manifest: filepath.Join(state, "manifest.json"),
	}, nil
}

func validateStagingRoot(root string, in Input) error {
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || resolved != root {
		return errors.New("invalid staging root")
	}

	info, err := os.Lstat(root)
	if err != nil {
		return err
	}

	if err := validateStageOwner(info); err != nil {
		return err
	}

	if _, err := os.Lstat(filepath.Join(root, "state")); !os.IsNotExist(err) {
		return errors.New("refusing existing staged state")
	}

	return validateStageImages(in)
}

func createStageLayout(stage string) error {
	for _, name := range []string{"images", "firmware", "vms"} {
		if err := os.Mkdir(filepath.Join(stage, name), 0o700); err != nil {
			return err
		}
	}

	return nil
}

func populateStage(ctx context.Context, stage, state string, in Input) error {
	manifest, err := copyStagedInputs(ctx, stage, state, in)
	if err != nil {
		return err
	}

	return writeStageManifest(stage, manifest)
}

func copyStagedInputs(ctx context.Context, stage, state string, in Input) (agent.Manifest, error) {
	for _, im := range in.Images {
		if err := copyApproved(ctx, im.Source, filepath.Join(stage, "images", im.Name), im.SHA256); err != nil {
			return agent.Manifest{}, err
		}

		if err := validateQCOW(filepath.Join(stage, "images", im.Name)); err != nil {
			return agent.Manifest{}, err
		}
	}

	if err := copyApproved(
		ctx,
		in.FirmwareSource,
		filepath.Join(stage, "firmware", "CLOUDHV.fd"),
		in.FirmwareSHA256,
	); err != nil {
		return agent.Manifest{}, err
	}

	return expectedStagedManifest(state, in), nil
}

func writeStageManifest(stage string, manifest agent.Manifest) error {
	data, err := json.Marshal(manifest)
	if err != nil {
		return err
	}

	f, err := os.OpenFile(filepath.Join(stage, "manifest.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}

	_, err = f.Write(append(data, '\n'))
	if err == nil {
		err = f.Sync()
	}

	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}

	return err
}

func syncStageDirectories(stage string) error {
	for _, dir := range []string{
		filepath.Join(stage, "images"),
		filepath.Join(stage, "firmware"),
		filepath.Join(stage, "vms"),
		stage,
	} {
		if err := syncStageDir(dir); err != nil {
			return err
		}
	}

	return nil
}

func syncStageDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}

	err = f.Sync()

	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}

	return err
}

func commitStagedRoot(ctx context.Context, root, stage, state string, fence Fence) error {
	if err := fence.Check(ctx); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, state, unix.RENAME_NOREPLACE); err != nil {
		return fmt.Errorf("publish state: %w", err)
	}

	parent, err := os.Open(root)
	if err != nil {
		return err
	}

	syncErr := parent.Sync()
	closeErr := parent.Close()

	if syncErr != nil {
		return syncErr
	}

	return closeErr
}

func validateStageRequest(ctx context.Context, root string, in Input, fence Fence) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("staging deadline required")
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if fence == nil {
		return errors.New("staging fence required")
	}

	if err := fence.Check(ctx); err != nil {
		return err
	}

	if !filepath.IsAbs(root) || filepath.Clean(root) != root || root == "/" || len(in.Images) == 0 {
		return errors.New("invalid staging scope")
	}

	return nil
}

func validateStageOwner(info os.FileInfo) error {
	owner, ok := info.Sys().(*syscall.Stat_t)

	uid := os.Geteuid()
	if uid < 0 || uint64(uid) > uint64(^uint32(0)) {
		return errors.New("invalid effective user ID")
	}

	if !ok || owner.Uid != uint32(uid) || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("staging root must be private")
	}

	return nil
}

func validateStageImages(in Input) error {
	names := map[string]bool{}
	for _, im := range in.Images {
		if im.Name == "" || filepath.Base(im.Name) != im.Name || !strings.HasSuffix(im.Name, ".qcow2") || names[im.Name] ||
			!validDigest(im.SHA256) {
			return errors.New("invalid image identity")
		}

		names[im.Name] = true
	}

	if !validDigest(in.FirmwareSHA256) {
		return errors.New("invalid firmware digest")
	}

	return nil
}
