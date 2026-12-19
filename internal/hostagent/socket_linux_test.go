//go:build linux

package hostagent

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSocketRootMustBeOwnedDirectory(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o750); err != nil {
		t.Fatal(err)
	}

	if err := CheckSocketRoot(root); err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}

	if err := CheckSocketRoot(link); err == nil {
		t.Fatal("symlink accepted")
	}

	if err := os.Chmod(root, 0o777); err != nil {
		t.Fatal(err)
	}

	if err := CheckSocketRoot(root); err == nil {
		t.Fatal("world-writable directory accepted")
	}

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := CheckSocketRoot(file); err == nil {
		t.Fatal("regular file accepted")
	}
}

func TestEnsureSocketRootCreatesTightensAndRefusesFile(t *testing.T) {
	directory := t.TempDir()
	root := filepath.Join(directory, "ch-capi")

	if err := EnsureSocketRoot(root); err != nil {
		t.Fatal(err)
	}

	if mode := socketRootMode(t, root); mode != 0o750 {
		t.Fatalf("created mode = %o, want 750", mode)
	}

	if err := EnsureSocketRoot(root); err != nil {
		t.Fatalf("existing root rejected: %v", err)
	}

	if err := os.Chmod(root, 0o777); err != nil {
		t.Fatal(err)
	}

	if err := EnsureSocketRoot(root); err != nil {
		t.Fatal(err)
	}

	if mode := socketRootMode(t, root); mode != 0o750 {
		t.Fatalf("tightened mode = %o, want 750", mode)
	}

	file := filepath.Join(directory, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := EnsureSocketRoot(file)
	if err == nil || !strings.Contains(err.Error(), "HostAgent API socket root is not an owned directory") {
		t.Fatalf("file error = %v", err)
	}

	if err := EnsureSocketRoot(filepath.Join(file, "child")); err == nil {
		t.Fatal("file component accepted")
	}
}

func TestEnsureSocketRootIsRecreatedAfterRemoval(t *testing.T) {
	directory := t.TempDir()
	parent := filepath.Join(directory, "nested")
	root := filepath.Join(parent, "ch-capi")

	if err := EnsureSocketRoot(root); err != nil {
		t.Fatal(err)
	}

	if err := os.RemoveAll(parent); err != nil {
		t.Fatal(err)
	}

	if err := EnsureSocketRoot(root); err != nil {
		t.Fatalf("recreate after removal: %v", err)
	}

	if mode := socketRootMode(t, root); mode != 0o750 {
		t.Fatalf("recreated mode = %o, want 750", mode)
	}
}

func TestEnsureSocketRootRejectsSymlinkComponents(t *testing.T) {
	directory := t.TempDir()
	target := filepath.Join(directory, "target")

	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(directory, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{link, filepath.Join(link, "child")} {
		if err := EnsureSocketRoot(path); err == nil {
			t.Fatalf("symlink path accepted: %s", path)
		}
	}

	if mode := socketRootMode(t, target); mode != 0o700 {
		t.Fatalf("symlink target mode changed to %o", mode)
	}

	if _, err := os.Lstat(filepath.Join(target, "child")); !os.IsNotExist(err) {
		t.Fatalf("symlink target was modified: %v", err)
	}
}

func TestEnsureSocketRootRejectsInvalidPaths(t *testing.T) {
	for _, path := range []string{"", ".", "relative/path", "/", "/tmp/../tmp", "/tmp/", "//tmp", "/tmp//ch-capi"} {
		err := EnsureSocketRoot(path)
		if err == nil || err.Error() != invalidSocketRootMessage {
			t.Fatalf("path %q error = %v", path, err)
		}
	}
}

func TestEnsureSocketRootOwnershipRulesWithoutRoot(t *testing.T) {
	const callerUID = 2000

	t.Run("foreign ancestor tolerated for existing root", func(t *testing.T) {
		fs := newSyntheticSocketRootFS(callerUID)
		fs.entries["/"] = socketRootInfo(0, 0o755)
		fs.entries["/tmp"] = socketRootInfo(0, 0o755)
		fs.entries["/tmp/root"] = socketRootInfo(callerUID, 0o750)

		if err := ensureSocketRoot("/tmp/root", fs.ops(), callerUID); err != nil {
			t.Fatal(err)
		}

		if len(fs.mkdirs) != 0 || len(fs.chmods) != 0 {
			t.Fatalf("unexpected mutations: mkdirs=%v chmods=%v", fs.mkdirs, fs.chmods)
		}
	})

	t.Run("existing root wrong owner rejected", func(t *testing.T) {
		fs := newSyntheticSocketRootFS(callerUID)
		fs.entries["/"] = socketRootInfo(0, 0o755)
		fs.entries["/tmp"] = socketRootInfo(0, 0o755)
		fs.entries["/tmp/root"] = socketRootInfo(1000, 0o750)

		err := ensureSocketRoot("/tmp/root", fs.ops(), callerUID)
		if err == nil || !strings.Contains(err.Error(), "HostAgent API socket root is not an owned directory") {
			t.Fatalf("error = %v", err)
		}

		if len(fs.mkdirs) != 0 || len(fs.chmods) != 0 {
			t.Fatalf("unexpected mutations: mkdirs=%v chmods=%v", fs.mkdirs, fs.chmods)
		}
	})

	t.Run("created ancestor requires owned child", func(t *testing.T) {
		fs := newSyntheticSocketRootFS(callerUID)
		fs.entries["/"] = socketRootInfo(0, 0o755)
		fs.entries["/tmp"] = socketRootInfo(0, 0o755)
		fs.entries["/tmp/new/root"] = socketRootInfo(1000, 0o750)

		err := ensureSocketRoot("/tmp/new/root", fs.ops(), callerUID)
		if err == nil || !strings.Contains(err.Error(), "HostAgent API socket root is not owned by the calling user") {
			t.Fatalf("error = %v", err)
		}

		if len(fs.mkdirs) != 1 || fs.mkdirs[0] != "/tmp/new" {
			t.Fatalf("mkdirs = %v", fs.mkdirs)
		}
	})

	t.Run("lstat error is reported", func(t *testing.T) {
		fs := newSyntheticSocketRootFS(callerUID)
		fs.entries["/"] = socketRootInfo(0, 0o755)
		fs.entries["/tmp"] = socketRootInfo(0, 0o755)
		fs.lstatErrors["/tmp/root"] = os.ErrPermission

		if err := ensureSocketRoot("/tmp/root", fs.ops(), callerUID); err == nil {
			t.Fatal("lstat error accepted")
		}
	})
}

func TestEnsureRecordedSocketRootUsesRecordedPath(t *testing.T) {
	directory := t.TempDir()
	socketRoot := filepath.Join(directory, "recorded", "ch-capi")
	settings := legacySettings()
	settings.SocketRoot = socketRoot

	path := filepath.Join(directory, settingsFileName)
	if err := os.WriteFile(path, []byte(settings.Render()), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := EnsureRecordedSocketRoot(directory)
	if err != nil {
		t.Fatal(err)
	}

	if got != socketRoot {
		t.Fatalf("socket root = %q, want %q", got, socketRoot)
	}

	if mode := socketRootMode(t, socketRoot); mode != 0o750 {
		t.Fatalf("mode = %o, want 750", mode)
	}

	if err := os.RemoveAll(filepath.Join(directory, "recorded")); err != nil {
		t.Fatal(err)
	}

	if _, err := EnsureRecordedSocketRoot(directory); err != nil {
		t.Fatalf("recreate recorded root: %v", err)
	}

	missing := t.TempDir()
	if _, err := EnsureRecordedSocketRoot(missing); err == nil ||
		!strings.Contains(err.Error(), "HostAgent settings are missing") {
		t.Fatalf("missing settings error = %v", err)
	}
}

func socketRootMode(t *testing.T, path string) os.FileMode {
	t.Helper()

	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}

	return info.Mode().Perm()
}

type syntheticSocketRootInfo struct {
	mode os.FileMode
	uid  uint32
}

func (i syntheticSocketRootInfo) Name() string       { return "synthetic" }
func (i syntheticSocketRootInfo) Size() int64        { return 0 }
func (i syntheticSocketRootInfo) Mode() os.FileMode  { return i.mode }
func (i syntheticSocketRootInfo) ModTime() time.Time { return time.Time{} }
func (i syntheticSocketRootInfo) IsDir() bool        { return i.mode.IsDir() }
func (i syntheticSocketRootInfo) Sys() any           { return &syscall.Stat_t{Uid: i.uid} }

func socketRootInfo(uid uint32, mode os.FileMode) syntheticSocketRootInfo {
	return syntheticSocketRootInfo{mode: os.ModeDir | mode, uid: uid}
}

type syntheticSocketRootFS struct {
	entries     map[string]os.FileInfo
	lstatErrors map[string]error
	mkdirErrors map[string]error
	chmodErrors map[string]error
	createdUID  uint32
	mkdirs      []string
	chmods      []os.FileMode
}

func newSyntheticSocketRootFS(createdUID uint32) *syntheticSocketRootFS {
	return &syntheticSocketRootFS{
		entries:     map[string]os.FileInfo{},
		lstatErrors: map[string]error{},
		mkdirErrors: map[string]error{},
		chmodErrors: map[string]error{},
		createdUID:  createdUID,
	}
}

func (f *syntheticSocketRootFS) ops() socketRootOps {
	return socketRootOps{lstat: f.lstat, mkdir: f.mkdir, chmod: f.chmod}
}

func (f *syntheticSocketRootFS) lstat(path string) (os.FileInfo, error) {
	if err, ok := f.lstatErrors[path]; ok {
		return nil, err
	}

	info, ok := f.entries[path]
	if !ok {
		return nil, &os.PathError{Op: "lstat", Path: path, Err: os.ErrNotExist}
	}

	return info, nil
}

func (f *syntheticSocketRootFS) mkdir(path string, mode os.FileMode) error {
	if err, ok := f.mkdirErrors[path]; ok {
		return err
	}

	f.mkdirs = append(f.mkdirs, path)
	f.entries[path] = socketRootInfo(f.createdUID, mode)

	return nil
}

func (f *syntheticSocketRootFS) chmod(path string, mode os.FileMode) error {
	if err, ok := f.chmodErrors[path]; ok {
		return err
	}

	f.chmods = append(f.chmods, mode)

	info, ok := f.entries[path].(syntheticSocketRootInfo)
	if ok {
		f.entries[path] = socketRootInfo(info.uid, mode)
	}

	return nil
}
