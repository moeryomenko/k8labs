//go:build linux

package hostagent

import (
	"bytes"
	"context"
	"crypto/rand"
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
	"time"

	"golang.org/x/sys/unix"
)

// Rotation records both the active directory and the retained prior private
// directory. The caller must reconcile and remove the prior directory under its
// fence after confirming that no consumer still needs it.
type Rotation struct{ Current, Previous, Journal string }

type rotationIntent struct {
	Version   int    `json:"version"`
	Previous  string `json:"previous"`
	OldDigest string `json:"old_digest"`
	NewDigest string `json:"new_digest"`
}

// PublishServerRotation atomically exchanges a verified current TLS directory
// with a new one. It preserves CA and manager credentials, refuses substitutions
// and keeps the previous private directory for explicit reconciliation. A
// nonzero result with an error means the exchange occurred and must be inspected.
func PublishServerRotation(
	ctx context.Context,
	parent, oldAddress, newAddress string,
	old, updated Certificates,
	now time.Time,
	fence Fence,
) (Rotation, error) {
	if err := validateRotationRequest(ctx, parent, oldAddress, newAddress, old, updated, now, fence); err != nil {
		return Rotation{}, err
	}

	fd, root, initial, err := openRotationParent(parent, old)
	if err != nil {
		return Rotation{}, err
	}

	defer func() { _ = unix.Close(fd) }()
	defer func() { _ = root.Close() }()

	temp, journal, err := createRotationStaging(root)
	if err != nil {
		return Rotation{}, err
	}

	swapped := false
	defer func() {
		if !swapped {
			_ = root.RemoveAll(temp)
			_ = root.Remove(journal)
		}
	}()

	if err := stageRotation(ctx, root, fd, temp, journal, old, updated, fence); err != nil {
		return Rotation{}, err
	}

	if err := verifyRotationExchangeReady(ctx, fd, old, initial, fence); err != nil {
		return Rotation{}, err
	}

	if err := unix.Renameat2(fd, temp, fd, "tls", unix.RENAME_EXCHANGE); err != nil {
		return Rotation{}, fmt.Errorf("exchange credentials: %w", err)
	}

	swapped = true
	result := Rotation{
		Current:  filepath.Join(parent, "tls"),
		Previous: filepath.Join(parent, temp),
		Journal:  filepath.Join(parent, journal),
	}

	return finalizeSwappedRotation(ctx, fd, fence, result)
}

func validateRotationRequest(
	ctx context.Context,
	parent, oldAddress, newAddress string,
	old, updated Certificates,
	now time.Time,
	fence Fence,
) error {
	if fence == nil {
		return errors.New("rotation requires a fence")
	}

	deadline, ok := ctx.Deadline()
	if !ok || !deadline.After(time.Now()) {
		return errors.New("rotation requires a future deadline")
	}

	if err := VerifyCertificates(old, oldAddress, now); err != nil {
		return err
	}

	if err := VerifyCertificates(updated, newAddress, now); err != nil {
		return err
	}

	return validateRotationIdentity(ctx, parent, old, updated, fence)
}

func openRotationParent(parent string, old Certificates) (int, *os.Root, unix.Stat_t, error) {
	fd, root, err := openCredentialParent(parent)
	if err != nil {
		return 0, nil, unix.Stat_t{}, err
	}

	if err := rejectPendingRotation(fd); err != nil {
		_ = root.Close()
		_ = unix.Close(fd)

		return 0, nil, unix.Stat_t{}, err
	}

	initial, err := checkPublished(fd, "tls", old)
	if err != nil {
		_ = root.Close()
		_ = unix.Close(fd)

		return 0, nil, unix.Stat_t{}, err
	}

	return fd, root, initial, nil
}

func createRotationStaging(root *os.Root) (temp, journal string, resultErr error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", "", err
	}

	suffix := hex.EncodeToString(nonce[:])
	temp = ".tls-previous-" + suffix
	journal = ".rotation-" + suffix + ".json"

	if err := root.Mkdir(temp, 0o700); err != nil {
		return "", "", err
	}

	return temp, journal, nil
}

func stageRotation(
	ctx context.Context,
	root *os.Root,
	fd int,
	temp, journal string,
	old, updated Certificates,
	fence Fence,
) error {
	for _, item := range credentialFiles(updated) {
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

	if err := syncStagedDirectory(fd, temp); err != nil {
		return err
	}

	intent := rotationIntent{
		Version:   1,
		Previous:  temp,
		OldDigest: credentialDigest(old),
		NewDigest: credentialDigest(updated),
	}

	journalBytes, err := json.Marshal(intent)
	if err != nil {
		return err
	}

	if err := writeCredential(root, journal, journalBytes); err != nil {
		return err
	}

	return unix.Fsync(fd)
}

func verifyRotationExchangeReady(
	ctx context.Context,
	fd int,
	old Certificates,
	initial unix.Stat_t,
	fence Fence,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if err := fence.Check(ctx); err != nil {
		return err
	}

	current, err := checkPublished(fd, "tls", old)
	if err != nil || current.Dev != initial.Dev || current.Ino != initial.Ino {
		return errors.New("current credentials changed during rotation")
	}

	return ctx.Err()
}

func finalizeSwappedRotation(ctx context.Context, fd int, fence Fence, result Rotation) (Rotation, error) {
	if err := unix.Fsync(fd); err != nil {
		return result, fmt.Errorf("credentials exchanged; directory sync failed: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return result, fmt.Errorf("credentials exchanged; reconciliation required: %w", err)
	}

	if err := fence.Check(ctx); err != nil {
		return result, fmt.Errorf("credentials exchanged; fence lost: %w", err)
	}

	return result, nil
}

func validateRotationIdentity(ctx context.Context, parent string, old, updated Certificates, fence Fence) error {
	if !bytes.Equal(old.CACert, updated.CACert) || !bytes.Equal(old.CAKey, updated.CAKey) ||
		!bytes.Equal(old.ManagerCert, updated.ManagerCert) ||
		!bytes.Equal(old.ManagerKey, updated.ManagerKey) {
		return errors.New("rotation changed CA or manager identity")
	}

	if err := checkPrivateParent(parent); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := fence.Check(ctx); err != nil {
		return err
	}

	return nil
}

func credentialDigest(bundle Certificates) string {
	h := sha256.New()

	for _, item := range credentialFiles(bundle) {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(item.name)))
		_, _ = h.Write(size[:])
		_, _ = h.Write([]byte(item.name))
		binary.BigEndian.PutUint64(size[:], uint64(len(item.raw)))
		_, _ = h.Write(size[:])
		_, _ = h.Write(item.raw)
	}

	return hex.EncodeToString(h.Sum(nil))
}

func rejectPendingRotation(parentFD int) error {
	duplicate, err := unix.Dup(parentFD)
	if err != nil {
		return err
	}

	dir := os.NewFile(uintptr(duplicate), "credentials")
	defer func() { _ = dir.Close() }()

	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".rotation-") || strings.HasPrefix(entry.Name(), ".tls-") ||
			strings.HasPrefix(entry.Name(), ".ssh-") ||
			strings.HasPrefix(entry.Name(), ".k8labs-publish-") {
			return errors.New("unresolved credential transaction requires reconciliation")
		}
	}

	return nil
}

// InspectServerRotation reads a durable intent and verifies both directory
// identities without changing files. A caller-owned fence must remain held.
// The phase is "staged" before exchange, "exchanged" after it, or a
// "cleanup-pending-*" phase if prior cleanup removed the other directory.
func InspectServerRotation(
	ctx context.Context,
	parent, journalName string,
	old, updated Certificates,
	fence Fence,
) (Rotation, string, error) {
	if okErr := validateRotationInspection(ctx, parent, journalName, fence); okErr != nil {
		return Rotation{}, "", okErr
	}

	suffix, err := rotationJournalSuffix(journalName)
	if err != nil {
		return Rotation{}, "", err
	}

	fd, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return Rotation{}, "", err
	}

	defer func() { _ = unix.Close(fd) }()

	previous, err := readRotationPrevious(fd, journalName, suffix, old, updated)
	if err != nil {
		return Rotation{}, "", err
	}

	result := Rotation{
		Current:  filepath.Join(parent, "tls"),
		Previous: filepath.Join(parent, previous),
		Journal:  filepath.Join(parent, journalName),
	}

	phase, ok := classifyRotationPhase(fd, previous, old, updated)
	if !ok {
		return Rotation{}, "", errors.New("rotation directories do not match the journal")
	}

	return result, phase, nil
}

func rotationJournalSuffix(journalName string) (string, error) {
	suffix := strings.TrimSuffix(strings.TrimPrefix(journalName, ".rotation-"), ".json")

	decoded, err := hex.DecodeString(suffix)
	if err != nil || len(decoded) != 16 || hex.EncodeToString(decoded) != suffix {
		return "", errors.New("invalid rotation journal identity")
	}

	return suffix, nil
}

func readRotationPrevious(
	fd int,
	journalName, suffix string,
	old, updated Certificates,
) (string, error) {
	journalFD, err := unix.Openat(fd, journalName, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}

	file := os.NewFile(uintptr(journalFD), journalName)
	defer func() { _ = file.Close() }()

	raw, err := readRotationJournal(file)
	if err != nil {
		return "", err
	}

	return validateRotationIntent(old, updated, suffix, raw)
}

func classifyRotationPhase(fd int, previous string, old, updated Certificates) (string, bool) {
	_, activeOld := checkPublished(fd, "tls", old)
	_, stagedNew := checkPublished(fd, previous, updated)
	_, activeNew := checkPublished(fd, "tls", updated)
	_, stagedOld := checkPublished(fd, previous, old)

	if activeOld == nil && stagedNew == nil {
		return statusStaged, true
	}

	if activeNew == nil && stagedOld == nil {
		return statusExchanged, true
	}

	return classifyCleanupPhase(fd, previous, activeOld, activeNew)
}

func classifyCleanupPhase(fd int, previous string, activeOld, activeNew error) (string, bool) {
	var previousStat unix.Stat_t
	if err := unix.Fstatat(fd, previous, &previousStat, unix.AT_SYMLINK_NOFOLLOW); errors.Is(err, unix.ENOENT) {
		if activeOld == nil {
			return "cleanup-pending-old", true
		}

		if activeNew == nil {
			return "cleanup-pending-new", true
		}
	}

	return "", false
}

func readRotationJournal(file *os.File) ([]byte, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || stat.Nlink != 1 || int64(stat.Uid) != int64(os.Geteuid()) ||
		info.Mode().Perm()&0o077 != 0 ||
		info.Size() > 4096 {
		return nil, errors.New("unsafe rotation journal")
	}

	raw, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil || len(raw) > 4096 {
		return nil, errors.New("invalid rotation journal")
	}

	return raw, nil
}

func validateRotationIntent(old, updated Certificates, suffix string, raw []byte) (string, error) {
	var intent rotationIntent

	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&intent); err != nil {
		return "", err
	}

	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return "", errors.New("invalid trailing rotation journal data")
	}

	canonical, err := json.Marshal(intent)
	if err != nil || !bytes.Equal(raw, canonical) {
		return "", errors.New("noncanonical rotation journal")
	}

	previous := ".tls-previous-" + suffix
	if intent.Version != 1 || intent.Previous != previous || intent.OldDigest != credentialDigest(old) ||
		intent.NewDigest != credentialDigest(updated) {
		return "", errors.New("rotation journal identity mismatch")
	}

	return previous, nil
}

func validateRotationInspection(ctx context.Context, parent, journalName string, fence Fence) error {
	if fence == nil {
		return errors.New("inspection requires a fence")
	}

	deadline, ok := ctx.Deadline()
	if !ok || !deadline.After(time.Now()) {
		return errors.New("inspection requires a future deadline")
	}

	if err := checkPrivateParent(parent); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := fence.Check(ctx); err != nil {
		return err
	}

	if !strings.HasPrefix(journalName, ".rotation-") || !strings.HasSuffix(journalName, ".json") ||
		filepath.Base(journalName) != journalName {
		return errors.New("invalid rotation journal name")
	}

	return nil
}

// FinalizeServerRotation removes the inactive credential directory and intent
// only after inspecting both identities. An interrupted cleanup leaves the
// intent in place and blocks further mutations until it is reconciled.
func FinalizeServerRotation(
	ctx context.Context,
	parent, journalName string,
	old, updated Certificates,
	fence Fence,
) error {
	result, phase, err := InspectServerRotation(ctx, parent, journalName, old, updated, fence)
	if err != nil {
		return err
	}

	if err := checkRotationCleanupReady(ctx, fence); err != nil {
		return err
	}

	fd, root, err := openCredentialParent(parent)
	if err != nil {
		return err
	}

	defer func() { _ = unix.Close(fd) }()
	defer func() { _ = root.Close() }()

	active := activeRotationCertificates(phase, old, updated)
	if _, err := checkPublished(fd, "tls", active); err != nil {
		return err
	}

	if err := removeInactiveRotation(fd, root, result, phase, old, updated); err != nil {
		return err
	}

	return completeRotationCleanup(ctx, fd, root, journalName, fence, active)
}

func checkRotationCleanupReady(ctx context.Context, fence Fence) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	return fence.Check(ctx)
}

func activeRotationCertificates(phase string, old, updated Certificates) Certificates {
	if phase == statusExchanged || phase == "cleanup-pending-new" {
		return updated
	}

	return old
}

func removeInactiveRotation(
	fd int,
	root *os.Root,
	result Rotation,
	phase string,
	old, updated Certificates,
) error {
	if phase != statusStaged && phase != statusExchanged {
		return nil
	}

	inactive := old
	if phase == statusStaged {
		inactive = updated
	}

	previous := filepath.Base(result.Previous)
	if _, err := checkPublished(fd, previous, inactive); err != nil {
		return err
	}

	if err := root.RemoveAll(previous); err != nil {
		return fmt.Errorf("rotation cleanup incomplete: %w", err)
	}

	if err := unix.Fsync(fd); err != nil {
		return fmt.Errorf("rotation cleanup incomplete: %w", err)
	}

	return nil
}

func completeRotationCleanup(
	ctx context.Context,
	fd int,
	root *os.Root,
	journalName string,
	fence Fence,
	active Certificates,
) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("rotation cleanup incomplete: %w", err)
	}

	if err := fence.Check(ctx); err != nil {
		return fmt.Errorf("rotation cleanup incomplete: %w", err)
	}

	if _, err := checkPublished(fd, "tls", active); err != nil {
		return fmt.Errorf("rotation cleanup incomplete: %w", err)
	}

	if err := root.Remove(journalName); err != nil {
		return fmt.Errorf("rotation cleanup incomplete: %w", err)
	}

	if err := unix.Fsync(fd); err != nil {
		return fmt.Errorf("rotation journal removed; sync failed: %w", err)
	}

	return nil
}

type credentialFile struct {
	name string
	raw  []byte
}

func credentialFiles(bundle Certificates) []credentialFile {
	return []credentialFile{
		{"ca.crt", bundle.CACert},
		{"ca.key", bundle.CAKey},
		{"server.crt", bundle.ServerCert},
		{"server.key", bundle.ServerKey},
		{"manager.crt", bundle.ManagerCert},
		{"manager.key", bundle.ManagerKey},
	}
}

func checkPublished(parentFD int, name string, expected Certificates) (unix.Stat_t, error) {
	return checkPrivateDirectory(parentFD, name, credentialFiles(expected))
}

func checkPrivateDirectory(parentFD int, name string, expected []credentialFile) (unix.Stat_t, error) {
	var empty unix.Stat_t
	if filepath.Base(name) != name || name == "." || name == ".." {
		return empty, errors.New("invalid credential directory name")
	}

	fd, err := unix.Openat(parentFD, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return empty, err
	}

	dir := os.NewFile(uintptr(fd), "tls")

	return inspectPrivateDirectory(expected, empty, fd, dir)
}

func inspectPrivateDirectory(expected []credentialFile, empty unix.Stat_t, fd int, dir *os.File) (unix.Stat_t, error) {
	var err error

	defer func() { _ = dir.Close() }()

	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return empty, err
	}

	if int64(stat.Uid) != int64(os.Geteuid()) || stat.Mode&0o077 != 0 {
		return empty, errors.New("published credentials directory is not private and owned")
	}

	entries, err := dir.ReadDir(-1)
	if err != nil || len(entries) != len(expected) {
		return empty, errors.New("unexpected published credential files")
	}

	for _, item := range expected {
		fileFD, err := unix.Openat(fd, item.name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
		if err != nil {
			return empty, err
		}

		file := os.NewFile(uintptr(fileFD), item.name)

		info, err := file.Stat()
		if err != nil {
			_ = file.Close()
			return empty, err
		}

		if err := validatePrivateFile(item, file, info); err != nil {
			return empty, err
		}
	}

	return stat, nil
}

func validatePrivateFile(item credentialFile, file *os.File, info os.FileInfo) error {
	fileStat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || fileStat.Nlink != 1 || int64(fileStat.Uid) != int64(os.Geteuid()) ||
		info.Mode().Perm()&0o077 != 0 ||
		info.Size() > 65536 {
		_ = file.Close()
		return errors.New("unsafe published credential file")
	}

	raw, readErr := io.ReadAll(io.LimitReader(file, 65537))

	closeErr := file.Close()
	if readErr != nil || closeErr != nil || !bytes.Equal(raw, item.raw) {
		return errors.New("published credential content changed")
	}

	return nil
}
