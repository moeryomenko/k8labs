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
	if fence == nil {
		return Rotation{}, errors.New("rotation requires a fence")
	}
	deadline, ok := ctx.Deadline()
	if !ok || !deadline.After(time.Now()) {
		return Rotation{}, errors.New("rotation requires a future deadline")
	}
	if err := VerifyCertificates(old, oldAddress, now); err != nil {
		return Rotation{}, err
	}
	if err := VerifyCertificates(updated, newAddress, now); err != nil {
		return Rotation{}, err
	}
	if err := validateRotationIdentity(ctx, parent, old, updated, fence); err != nil {
		return Rotation{}, err
	}
	fd, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return Rotation{}, err
	}
	defer func() { _ = unix.Close(fd) }()
	root, err := os.OpenRoot(parent)
	if err != nil {
		return Rotation{}, err
	}
	defer func() { _ = root.Close() }()
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil {
		return Rotation{}, err
	}
	info, err := root.Stat(".")
	if err != nil {
		return Rotation{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || uint64(stat.Dev) != uint64(opened.Dev) || stat.Ino != opened.Ino {
		return Rotation{}, errors.New("credential parent changed while opening")
	}
	if err := rejectPendingRotation(fd); err != nil {
		return Rotation{}, err
	}
	initial, err := checkPublished(fd, "tls", old)
	if err != nil {
		return Rotation{}, err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return Rotation{}, err
	}
	suffix := hex.EncodeToString(nonce[:])
	temp := ".tls-previous-" + suffix
	journal := ".rotation-" + suffix + ".json"
	if err := root.Mkdir(temp, 0o700); err != nil {
		return Rotation{}, err
	}
	swapped := false
	defer func() {
		if !swapped {
			_ = root.RemoveAll(temp)
			_ = root.Remove(journal)
		}
	}()
	for _, item := range credentialFiles(updated) {
		if err := ctx.Err(); err != nil {
			return Rotation{}, err
		}
		if err := fence.Check(ctx); err != nil {
			return Rotation{}, err
		}
		if err := writeCredential(root, filepath.Join(temp, item.name), item.raw); err != nil {
			return Rotation{}, err
		}
	}
	staged, err := unix.Openat(fd, temp, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return Rotation{}, err
	}
	syncErr := unix.Fsync(staged)
	closeErr := unix.Close(staged)
	if syncErr != nil {
		return Rotation{}, syncErr
	}
	if closeErr != nil {
		return Rotation{}, closeErr
	}
	intent := rotationIntent{
		Version:   1,
		Previous:  temp,
		OldDigest: credentialDigest(old),
		NewDigest: credentialDigest(updated),
	}
	journalBytes, err := json.Marshal(intent)
	if err != nil {
		return Rotation{}, err
	}
	if err := writeCredential(root, journal, journalBytes); err != nil {
		return Rotation{}, err
	}
	if err := unix.Fsync(fd); err != nil {
		return Rotation{}, err
	}
	if err := ctx.Err(); err != nil {
		return Rotation{}, err
	}
	if err := fence.Check(ctx); err != nil {
		return Rotation{}, err
	}
	current, err := checkPublished(fd, "tls", old)
	if err != nil || current.Dev != initial.Dev || current.Ino != initial.Ino {
		return Rotation{}, errors.New("current credentials changed during rotation")
	}
	if err := ctx.Err(); err != nil {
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
	suffix := strings.TrimSuffix(strings.TrimPrefix(journalName, ".rotation-"), ".json")
	decoded, err := hex.DecodeString(suffix)
	if err != nil || len(decoded) != 16 || hex.EncodeToString(decoded) != suffix {
		return Rotation{}, "", errors.New("invalid rotation journal identity")
	}
	fd, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return Rotation{}, "", err
	}
	defer func() { _ = unix.Close(fd) }()
	journalFD, err := unix.Openat(fd, journalName, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return Rotation{}, "", err
	}
	file := os.NewFile(uintptr(journalFD), journalName)
	defer func() { _ = file.Close() }()
	raw, rawErr := readRotationJournal(file)
	if rawErr != nil {
		return Rotation{}, "", rawErr
	}
	previous, previousErr := validateRotationIntent(old, updated, suffix, raw)
	if previousErr != nil {
		return Rotation{}, "", previousErr
	}
	result := Rotation{
		Current:  filepath.Join(parent, "tls"),
		Previous: filepath.Join(parent, previous),
		Journal:  filepath.Join(parent, journalName),
	}
	_, activeOld := checkPublished(fd, "tls", old)
	_, stagedNew := checkPublished(fd, previous, updated)
	_, activeNew := checkPublished(fd, "tls", updated)
	_, stagedOld := checkPublished(fd, previous, old)
	if activeOld == nil && stagedNew == nil {
		return result, statusStaged, nil
	}
	if activeNew == nil && stagedOld == nil {
		return result, statusExchanged, nil
	}
	var previousStat unix.Stat_t
	if err := unix.Fstatat(fd, previous, &previousStat, unix.AT_SYMLINK_NOFOLLOW); errors.Is(err, unix.ENOENT) {
		if activeOld == nil {
			return result, "cleanup-pending-old", nil
		}
		if activeNew == nil {
			return result, "cleanup-pending-new", nil
		}
	}
	return Rotation{}, "", errors.New("rotation directories do not match the journal")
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
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := fence.Check(ctx); err != nil {
		return err
	}
	fd, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	root, err := os.OpenRoot(parent)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	var fdStat unix.Stat_t
	if err := unix.Fstat(fd, &fdStat); err != nil {
		return err
	}
	info, err := root.Stat(".")
	if err != nil {
		return err
	}
	rootStat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || uint64(rootStat.Dev) != uint64(fdStat.Dev) || rootStat.Ino != fdStat.Ino {
		return errors.New("credential parent changed while opening")
	}
	active := old
	if phase == statusExchanged || phase == "cleanup-pending-new" {
		active = updated
	}
	if _, err := checkPublished(fd, "tls", active); err != nil {
		return err
	}
	if phase == statusStaged || phase == statusExchanged {
		inactive := old
		if phase == statusStaged {
			inactive = updated
		}
		if _, err := checkPublished(fd, filepath.Base(result.Previous), inactive); err != nil {
			return err
		}
		if err := root.RemoveAll(filepath.Base(result.Previous)); err != nil {
			return fmt.Errorf("rotation cleanup incomplete: %w", err)
		}
		if err := unix.Fsync(fd); err != nil {
			return fmt.Errorf("rotation cleanup incomplete: %w", err)
		}
	}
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
