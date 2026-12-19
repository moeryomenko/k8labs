package bootstrap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/moeryomenko/k8labs/internal/cancelio"
)

const (
	providerDeploymentPath = "config/manager/deployment.yaml"
	providerWebhooksPath   = "config/webhook/manifests.yaml"
	providerReleasePath    = "config/release/kustomization.yaml"
)

// ReleaseTree is an isolated source tree whose provider fragments were patched
// after its archive digest was verified. The caller owns cleanup and must keep
// the tree private and fenced until use; this is not a cluster authorization.
type ReleaseTree struct {
	Root, Kustomization string
	fingerprint         string
	sourceDigest        string
}

// BindReleaseTree requires the isolated release files to match the prepared
// fragments. A backend must still fence the tree against subsequent changes.
func BindReleaseTree(ctx context.Context, plan Prepared, tree ReleaseTree) (Prepared, error) {
	if err := requireDeadline(ctx); err != nil {
		return Prepared{}, err
	}

	if !filepath.IsAbs(tree.Root) || filepath.Clean(tree.Root) != tree.Root ||
		tree.Kustomization != filepath.Join(tree.Root, "config", "release") {
		return Prepared{}, errors.New("invalid release tree path")
	}

	return verifyReleaseFiles(ctx, plan, tree)
}

func verifyReleaseFiles(ctx context.Context, plan Prepared, tree ReleaseTree) (Prepared, error) {
	root, err := os.OpenRoot(tree.Root)
	if err != nil {
		return Prepared{}, err
	}
	defer func() { _ = root.Close() }()

	actual, err := fingerprintRelease(ctx, root)
	if err != nil {
		return Prepared{}, err
	}

	if tree.fingerprint == "" || actual != tree.fingerprint {
		return Prepared{}, errors.New("release tree changed or was not materialized")
	}

	for _, item := range []struct {
		path string
		want []byte
	}{{providerDeploymentPath, plan.ProviderDeployment}, {providerWebhooksPath, plan.ProviderWebhooks}, {providerReleasePath, plan.ProviderRelease}} {
		raw, err := readReleaseFile(root, item.path)
		if err != nil {
			return Prepared{}, err
		}

		if len(item.want) == 0 || !bytes.Equal(raw, item.want) {
			return Prepared{}, fmt.Errorf("release tree differs at %s", item.path)
		}
	}

	plan.ReleaseTree = tree

	return plan, nil
}

// MaterializeRelease extracts the entire digest-bound archive into a private,
// empty scratch directory, then patches only the three expected release files.
// On error the scratch directory may contain partial data and must be removed.
// It invokes no external process and performs no network or cluster actions.
func MaterializeRelease(
	ctx context.Context,
	archive, destination, digest, image, address, serverName string,
) (ReleaseTree, error) {
	if err := requireDeadline(ctx); err != nil {
		return ReleaseTree{}, err
	}

	if err := privateScratch(destination); err != nil {
		return ReleaseTree{}, err
	}

	source, err := Extract(ctx, archive, destination, digest)
	if err != nil {
		return ReleaseTree{}, err
	}

	root, err := os.OpenRoot(source)
	if err != nil {
		return ReleaseTree{}, err
	}

	defer func() { _ = root.Close() }()

	fingerprint, fingerprintErr := patchReleaseFiles(ctx, image, address, serverName, root)
	if fingerprintErr != nil {
		return ReleaseTree{}, fingerprintErr
	}

	return ReleaseTree{
		Root:          source,
		Kustomization: filepath.Join(source, "config", "release"),
		fingerprint:   fingerprint,
		sourceDigest:  digest,
	}, nil
}

func patchReleaseFiles(ctx context.Context, image, address, serverName string, root *os.Root) (string, error) {
	deployment, err := readReleaseFile(root, providerDeploymentPath)
	if err != nil {
		return "", err
	}

	webhooks, err := readReleaseFile(root, providerWebhooksPath)
	if err != nil {
		return "", err
	}

	release, err := readReleaseFile(root, providerReleasePath)
	if err != nil {
		return "", err
	}

	deployment, webhooks, err = PatchProvider(deployment, webhooks, image, address, serverName)
	if err != nil {
		return "", err
	}

	release, err = FilterRelease(release)
	if err != nil {
		return "", err
	}

	for _, item := range []struct {
		path string
		raw  []byte
	}{{providerDeploymentPath, deployment}, {providerWebhooksPath, webhooks}, {providerReleasePath, release}} {
		if err := ctx.Err(); err != nil {
			return "", err
		}

		if err := writeReleaseFile(root, item.path, item.raw); err != nil {
			return "", err
		}
	}

	fingerprint, err := fingerprintRelease(ctx, root)
	if err != nil {
		return "", err
	}

	return fingerprint, nil
}

func requireDeadline(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	deadline, ok := ctx.Deadline()
	if !ok || !deadline.After(time.Now()) {
		return errors.New("operation requires a future deadline")
	}

	return nil
}

func fingerprintRelease(ctx context.Context, root *os.Root) (string, error) {
	hasher := &releaseHasher{root: root, hash: sha256.New()}

	walk := func(path string, entry fs.DirEntry, walkErr error) error {
		return hasher.walk(ctx, path, entry, walkErr)
	}
	if err := fs.WalkDir(root.FS(), ".", walk); err != nil {
		return "", err
	}

	return hex.EncodeToString(hasher.hash.Sum(nil)), nil
}

type releaseHasher struct {
	root  *os.Root
	hash  hash.Hash
	count int
	total int64
}

func (h *releaseHasher) walk(ctx context.Context, path string, entry fs.DirEntry, walkErr error) error {
	if walkErr != nil {
		return walkErr
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	h.count++
	if h.count > 100000 {
		return errors.New("too many release files")
	}

	h.writePath(path)

	if entry.IsDir() {
		_, _ = h.hash.Write([]byte{0})
		return nil
	}

	_, _ = h.hash.Write([]byte{1})

	return h.hashFile(ctx, path)
}

func (h *releaseHasher) writePath(path string) {
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], uint64(len(path)))
	_, _ = h.hash.Write(size[:])
	_, _ = h.hash.Write([]byte(path))
}

func (h *releaseHasher) writeSize(n uint64) {
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], n)
	_, _ = h.hash.Write(size[:])
}

func (h *releaseHasher) hashFile(ctx context.Context, path string) error {
	info, err := h.root.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("invalid release entry %s", path)
	}

	encodedSize, err := validateReleaseEntry(path, info, h.total)
	if err != nil {
		return err
	}

	f, err := h.root.Open(path)
	if err != nil {
		return err
	}

	defer func() { _ = f.Close() }()

	h.writeSize(encodedSize)

	n, err := io.Copy(h.hash, io.LimitReader(cancelio.Reader(ctx, f), info.Size()+1))
	if err != nil {
		return err
	}

	if err := validateReleaseRead(f, path, info, n); err != nil {
		return err
	}

	h.total += n

	return nil
}

func validateReleaseEntry(path string, info os.FileInfo, total int64) (uint64, error) {
	fileSize := info.Size()
	if fileSize < 0 || fileSize > 1<<30 || total > (1<<30)-fileSize {
		return 0, fmt.Errorf("invalid release entry %s", path)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		return 0, fmt.Errorf("linked release entry %s", path)
	}

	return uint64(fileSize), nil
}

func validateReleaseRead(f *os.File, path string, info os.FileInfo, n int64) error {
	after, err := f.Stat()
	if err != nil || n != info.Size() || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
		return fmt.Errorf("release entry changed: %s", path)
	}

	return nil
}

func privateScratch(destination string) error {
	if !filepath.IsAbs(destination) || filepath.Clean(destination) != destination {
		return errors.New("scratch must be an absolute clean path")
	}

	resolved, err := filepath.EvalSymlinks(destination)
	if err != nil || resolved != destination {
		return errors.New("scratch must not contain symlinks")
	}

	info, err := os.Lstat(destination)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("scratch must be a private directory")
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int64(stat.Uid) != int64(os.Geteuid()) {
		return errors.New("scratch must be owned by the caller")
	}

	return nil
}

func readReleaseFile(root *os.Root, name string) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 8<<20 {
		return nil, fmt.Errorf("invalid release file %s", name)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		return nil, fmt.Errorf("linked release file %s", name)
	}

	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}

	defer func() { _ = f.Close() }()

	raw, err := io.ReadAll(io.LimitReader(f, (8<<20)+1))
	if err != nil {
		return nil, err
	}

	if len(raw) > 8<<20 {
		return nil, fmt.Errorf("release file too large: %s", name)
	}

	return raw, nil
}

func writeReleaseFile(root *os.Root, name string, raw []byte) error {
	if _, err := readReleaseFile(root, name); err != nil {
		return err
	}

	temp := name + ".k8labs-tmp"

	f, err := root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}

	_, writeErr := f.Write(raw)
	closeErr := f.Close()

	if writeErr != nil {
		return writeErr
	}

	if closeErr != nil {
		return closeErr
	}

	return root.Rename(temp, name)
}
