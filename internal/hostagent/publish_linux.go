//go:build linux

package hostagent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// PublishCredentials creates a new private tls directory beneath an owned,
// empty target name. It never replaces existing credentials. Fence ownership
// must remain valid through publication and any subsequent use. An error after
// publication requires inspection before retrying.
func PublishCredentials(
	ctx context.Context,
	parent string,
	bundle Certificates,
	address string,
	now time.Time,
	fence Fence,
) (string, error) {
	if err := VerifyCertificates(bundle, address, now); err != nil {
		return "", err
	}

	return publishPrivateDirectory(ctx, parent, "tls", ".tls-", credentialFiles(bundle), fence)
}

func publishPrivateDirectory(
	ctx context.Context,
	parent, target, prefix string,
	files []credentialFile,
	fence Fence,
) (string, error) {
	if okErr := validatePrivatePublication(ctx, parent, fence); okErr != nil {
		return "", okErr
	}

	fd, root, err := openCredentialParent(parent)
	if err != nil {
		return "", err
	}

	defer func() { _ = unix.Close(fd) }()
	defer func() { _ = root.Close() }()

	if err := rejectPendingRotation(fd); err != nil {
		return "", err
	}

	temp, err := createStagedDirectory(root, prefix)
	if err != nil {
		return "", err
	}

	defer func() { _ = root.RemoveAll(temp) }()

	if err := writeStagedCredentials(ctx, root, temp, files, fence); err != nil {
		return "", err
	}

	return finalizeStagedDirectory(ctx, fd, temp, parent, target, fence)
}

func openCredentialParent(parent string) (int, *os.Root, error) {
	fd, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return 0, nil, err
	}

	root, err := os.OpenRoot(parent)
	if err != nil {
		_ = unix.Close(fd)
		return 0, nil, err
	}

	if err := verifyCredentialParent(fd, root); err != nil {
		_ = root.Close()
		_ = unix.Close(fd)

		return 0, nil, err
	}

	return fd, root, nil
}

func verifyCredentialParent(fd int, root *os.Root) error {
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil {
		return err
	}

	rootInfo, err := root.Stat(".")
	if err != nil {
		return err
	}

	rootStat, ok := rootInfo.Sys().(*syscall.Stat_t)
	if !ok || uint64(rootStat.Dev) != uint64(opened.Dev) || rootStat.Ino != opened.Ino {
		return errors.New("credential parent changed while opening")
	}

	return nil
}

func createStagedDirectory(root *os.Root, prefix string) (string, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}

	temp := prefix + hex.EncodeToString(nonce[:])
	if err := root.Mkdir(temp, 0o700); err != nil {
		return "", err
	}

	return temp, nil
}

func writeStagedCredentials(
	ctx context.Context,
	root *os.Root,
	temp string,
	files []credentialFile,
	fence Fence,
) error {
	for _, item := range files {
		if err := ctx.Err(); err != nil {
			return err
		}

		if err := fence.Check(ctx); err != nil {
			return err
		}

		if err := writeCredential(root, filepath.Join(temp, item.name), item.raw); err != nil {
			return err
		}
	}

	return nil
}

func finalizeStagedDirectory(
	ctx context.Context,
	fd int,
	temp, parent, target string,
	fence Fence,
) (string, error) {
	if err := checkPrivateFence(ctx, fence); err != nil {
		return "", err
	}

	if err := syncStagedDirectory(fd, temp); err != nil {
		return "", err
	}

	if err := checkPublicationFence(ctx, fence); err != nil {
		return "", err
	}

	if err := unix.Renameat2(fd, temp, fd, target, unix.RENAME_NOREPLACE); err != nil {
		return "", fmt.Errorf("publish credentials: %w", err)
	}

	if err := unix.Fsync(fd); err != nil {
		return "", fmt.Errorf("credentials published; directory sync failed: %w", err)
	}

	return filepath.Join(parent, target), nil
}

func checkPrivateFence(ctx context.Context, fence Fence) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	return fence.Check(ctx)
}

func syncStagedDirectory(fd int, temp string) error {
	stagedFD, err := unix.Openat(fd, temp, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}

	syncErr := unix.Fsync(stagedFD)
	closeErr := unix.Close(stagedFD)

	if syncErr != nil {
		return syncErr
	}

	return closeErr
}

func validatePrivatePublication(ctx context.Context, parent string, fence Fence) error {
	if fence == nil {
		return errors.New("credential publication requires a fence")
	}

	deadline, ok := ctx.Deadline()
	if !ok || !deadline.After(time.Now()) {
		return errors.New("credential publication requires a future deadline")
	}

	if err := checkPrivateParent(parent); err != nil {
		return err
	}

	if err := fence.Check(ctx); err != nil {
		return err
	}

	return nil
}

func checkPrivateParent(parent string) error {
	if !filepath.IsAbs(parent) || filepath.Clean(parent) != parent || parent == "/" {
		return errors.New("invalid credential parent")
	}

	return verifyParentPermissions(parent)
}

func verifyParentPermissions(parent string) error {
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil || resolved != parent {
		return errors.New("credential parent contains symlinks")
	}

	info, err := os.Lstat(parent)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("credential parent must be private")
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int64(stat.Uid) != int64(os.Geteuid()) {
		return errors.New("credential parent must be owned")
	}

	return nil
}

func writeCredential(root *os.Root, path string, raw []byte) error {
	if len(raw) == 0 || len(raw) > 65536 {
		return errors.New("invalid credential size")
	}

	f, err := root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}

	_, writeErr := f.Write(raw)
	if writeErr == nil {
		writeErr = f.Sync()
	}

	closeErr := f.Close()

	if writeErr != nil {
		return writeErr
	}

	return closeErr
}
