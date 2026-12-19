package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

// PopulateFromDir publishes a verified generation from a pre-existing local
// mirror. It never downloads and refuses non-regular files and symlinks.
// root and mirror must be absolute isolated stores selected by the caller.
func PopulateFromDir(root, mirror string, lock []byte) (string, error) {
	return PopulateContext(context.Background(), root, mirror, lock)
}

func PopulateContext(ctx context.Context, root, mirror string, lock []byte) (string, error) {
	if err := validatePopulationPaths(ctx, root, mirror); err != nil {
		return "", err
	}

	i, err := ReadInventory(lock)
	if err != nil {
		return "", err
	}

	if err := checkLocksDirectory(root); err != nil {
		return "", err
	}

	destination := i.Directory(root)
	if err := verifyPopulationDestination(root, mirror, lock, destination); err != nil {
		return "", err
	}

	state, err := inspectPopulationRoot(root)
	if err != nil {
		return "", err
	}

	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}

	output, err := populateInRoot(ctx, root, mirror, lock, i, destination)
	if err != nil {
		cleanupPopulationRoot(root, state)
		return "", err
	}

	return output, nil
}

func populateInRoot(
	ctx context.Context,
	root, mirror string,
	lock []byte,
	i Inventory,
	destination string,
) (string, error) {
	rootHandle, err := os.OpenRoot(root)
	if err != nil {
		return "", err
	}
	defer func() { _ = rootHandle.Close() }()

	lease, err := lockStore(ctx, root, true)
	if err != nil {
		return "", err
	}

	defer func() { _ = lease.Close() }()

	locks, err := openLocksDirectory(rootHandle)
	if err != nil {
		return "", err
	}

	defer func() { _ = locks.Close() }()

	return populateGeneration(ctx, root, mirror, lock, i, rootHandle, locks, destination)
}

type populationRootState struct {
	rootExisted  bool
	locksExisted bool
	leaseExisted bool
}

func inspectPopulationRoot(root string) (populationRootState, error) {
	var state populationRootState

	paths := []struct {
		path  string
		state *bool
	}{
		{root, &state.rootExisted},
		{filepath.Join(root, "locks"), &state.locksExisted},
		{filepath.Join(root, ".populate.lock"), &state.leaseExisted},
	}
	for _, item := range paths {
		existed, err := pathExists(item.path)
		if err != nil {
			return populationRootState{}, err
		}

		*item.state = existed
	}

	return state, nil
}

func pathExists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if err == nil {
		return true, nil
	}

	if os.IsNotExist(err) {
		return false, nil
	}

	return false, err
}

// cleanupPopulationRoot removes only entries this attempt created. A published
// or unexpected tree is left intact rather than risking unrelated data.
func cleanupPopulationRoot(root string, state populationRootState) {
	locks := filepath.Join(root, "locks")
	if !state.locksExisted {
		entries, err := os.ReadDir(locks)
		if err != nil && !os.IsNotExist(err) {
			return
		}

		if len(entries) > 0 {
			return
		}

		if err == nil {
			_ = os.Remove(locks)
		}
	}

	if !state.leaseExisted {
		_ = os.Remove(filepath.Join(root, ".populate.lock"))
	}

	if !state.rootExisted {
		_ = os.Remove(root)
	}
}

func openLocksDirectory(rootHandle *os.Root) (*os.Root, error) {
	if err := rootHandle.Mkdir("locks", 0o700); err != nil && !os.IsExist(err) {
		return nil, err
	}

	stLocks, err := rootHandle.Lstat("locks")
	if err != nil || !stLocks.IsDir() || stLocks.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("cache locks is not a real directory")
	}

	return rootHandle.OpenRoot("locks")
}

func populateGeneration(
	ctx context.Context,
	root, mirror string,
	lock []byte,
	i Inventory,
	rootHandle, locks *os.Root,
	destination string,
) (string, error) {
	warm, err := checkWarmPopulation(root, locks, i)
	if err != nil {
		return "", err
	}

	if warm {
		return destination, nil
	}

	if err := runColdPopulation(ctx, root, mirror, lock, i, rootHandle); err != nil {
		return "", err
	}

	return destination, nil
}

func checkWarmPopulation(root string, locks *os.Root, i Inventory) (bool, error) {
	st, e := locks.Lstat(i.Digest)
	if e == nil {
		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("existing generation is not a real directory")
		}

		if err := verifyWarm(root, i); err != nil {
			return false, err
		}

		return true, nil
	}

	if !os.IsNotExist(e) {
		return false, e
	}

	return false, nil
}

func runColdPopulation(
	ctx context.Context,
	root, mirror string,
	lock []byte,
	i Inventory,
	rootHandle *os.Root,
) error {
	if mirror == "" {
		return fmt.Errorf("cold cache requires a local mirror")
	}

	if err := ValidateMirror(mirror, lock); err != nil {
		return err
	}

	src, err := os.OpenRoot(mirror)
	if err != nil {
		return err
	}

	defer func() { _ = src.Close() }()

	work, err := os.MkdirTemp(root, ".populate-")
	if err != nil {
		return err
	}

	defer func() { _ = os.RemoveAll(work) }()

	generation := i.Directory(work)
	if err := populateGenerationFiles(src, work, generation, lock, i); err != nil {
		return err
	}

	if err := publishGeneration(ctx, root, generation, i, rootHandle); err != nil {
		return err
	}

	return syncLocksDirectory(root)
}

func populateGenerationFiles(src *os.Root, work, generation string, lock []byte, i Inventory) error {
	if err := os.MkdirAll(generation, 0o700); err != nil {
		return err
	}

	if err := copyPopulationInputs(src, generation, i); err != nil {
		return err
	}

	if err := writePopulationMetadata(i, lock, generation); err != nil {
		return err
	}

	if err := verifyWarm(work, i); err != nil {
		return fmt.Errorf("mirror validation failed: %w", err)
	}

	return syncDirs(generation)
}

func copyPopulationInputs(src *os.Root, generation string, i Inventory) error {
	for _, a := range i.Artifacts {
		if err := copyMirrorFile(src, generation, a.CachePath); err != nil {
			return err
		}
	}

	for _, im := range i.Images {
		err := fs.WalkDir(src.FS(), im.CachePath, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}

			if d.IsDir() {
				return nil
			}

			if !d.Type().IsRegular() {
				return fmt.Errorf("non-regular OCI input %s", p)
			}

			return copyMirrorFile(src, generation, p)
		})
		if err != nil {
			return err
		}
	}

	return nil
}

func writePopulationMetadata(i Inventory, lock []byte, generation string) error {
	canonical, err := lockfile.Canonical(lock)
	if err != nil {
		return err
	}

	write := func(name string, data []byte) error {
		return writePopulationFile(generation, name, data)
	}

	return writeInventoryMetadata(i, canonical, write)
}

func writePopulationFile(generation, name string, data []byte) error {
	f, err := os.OpenFile(filepath.Join(generation, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}

	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}

	closeErr := f.Close()

	if err != nil {
		return err
	}

	return closeErr
}

func publishGeneration(ctx context.Context, root, generation string, i Inventory, rootHandle *os.Root) error {
	relative, err := filepath.Rel(root, generation)
	if err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	return rootHandle.Rename(relative, filepath.Join("locks", i.Digest))
}

func syncLocksDirectory(root string) error {
	dir, err := os.Open(filepath.Join(root, "locks"))
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()

	return dir.Sync()
}

func validatePopulationPaths(ctx context.Context, root, mirror string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if !filepath.IsAbs(root) || (mirror != "" && !filepath.IsAbs(mirror)) {
		return fmt.Errorf("cache and mirror must be absolute")
	}

	if err := isolatedRoot(root, true); err != nil {
		return err
	}

	return nil
}

func copyMirrorFile(src *os.Root, generation, name string) error {
	if err := requireRegular(src, name); err != nil {
		return err
	}

	f, err := src.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}

	defer func() { _ = f.Close() }()

	st, err := f.Stat()
	if err != nil {
		return err
	}

	if !st.Mode().IsRegular() {
		return fmt.Errorf("non-regular input %s", name)
	}

	dest := filepath.Join(generation, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}

	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}

	_, copyErr := io.Copy(out, f)
	if copyErr == nil {
		copyErr = out.Sync()
	}

	closeErr := out.Close()

	if copyErr != nil {
		return copyErr
	}

	return closeErr
}

func verifyPopulationDestination(root, mirror string, lock []byte, destination string) error {
	if _, err := os.Lstat(destination); os.IsNotExist(err) {
		if mirror == "" {
			return fmt.Errorf("cold cache requires a local mirror")
		}

		if err := ValidateMirror(mirror, lock); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else if _, err := os.Lstat(filepath.Join(root, ".populate.lock")); err != nil {
		return fmt.Errorf("existing generation lacks a valid lease: %w", err)
	}

	return nil
}

func writeInventoryMetadata(i Inventory, canonical []byte, write func(name string, data []byte) error) error {
	if err := write("lock.json", canonical); err != nil {
		return err
	}

	a := make([]artifactEntry, 0, len(i.Artifacts))

	var checks strings.Builder

	for _, v := range i.Artifacts {
		a = append(a, artifactEntry(v))
		fmt.Fprintf(&checks, "%s  %s\n", v.SHA256, v.CachePath)
	}

	images := make([]imageEntry, 0, len(i.Images))
	for _, v := range i.Images {
		ref, digest, _ := strings.Cut(v.Reference, "@")

		slash := strings.LastIndex(ref, "/")
		if tag := strings.LastIndex(ref, ":"); tag > slash {
			ref = ref[:tag]
		}

		images = append(images, imageEntry{v.ID, v.CachePath, ref + "@" + digest, digest, v.Platform})
	}

	writeJSON := func(name string, value any) error {
		b, err := json.Marshal(value)
		if err != nil {
			return err
		}

		return write(name, append(b, '\n'))
	}
	if err := writeJSON("artifacts.json", a); err != nil {
		return err
	}

	if err := writeJSON("oci-images.json", images); err != nil {
		return err
	}

	if err := write("checksums.txt", []byte(checks.String())); err != nil {
		return err
	}

	if err := writeJSON("complete.json", struct {
		Schema    int    `json:"schema_version"`
		Digest    string `json:"lock_sha256"`
		Artifacts int    `json:"artifact_count"`
		Images    int    `json:"oci_image_count"`
	}{1, i.Digest, len(a), len(images)}); err != nil {
		return err
	}

	return nil
}

func syncDirs(root string) error {
	var dirs []string

	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}

		if d.IsDir() {
			dirs = append(dirs, p)
		}

		return nil
	})
	if err != nil {
		return err
	}

	for _, dir := range slices.Backward(dirs) {
		f, err := os.Open(dir)
		if err != nil {
			return err
		}

		err = f.Sync()
		closeErr := f.Close()

		if err != nil {
			return err
		}

		if closeErr != nil {
			return closeErr
		}
	}

	return nil
}

// ValidateMirror checks required local inputs without creating a cache.
func ValidateMirror(mirror string, lock []byte) error {
	if !filepath.IsAbs(mirror) {
		return fmt.Errorf("mirror must be absolute")
	}

	if err := isolatedRoot(mirror, false); err != nil {
		return err
	}

	i, err := ReadInventory(lock)
	if err != nil {
		return err
	}

	r, err := os.OpenRoot(mirror)
	if err != nil {
		return err
	}

	defer func() { _ = r.Close() }()

	if err := validateMirrorArtifacts(i, r); err != nil {
		return err
	}

	for _, im := range i.Images {
		if err := verifyImage(r, im); err != nil {
			return fmt.Errorf("OCI %s: %w", im.ID, err)
		}
	}

	known, err := knownFiles(r, i)
	if err != nil {
		return err
	}

	return rejectUnknownMirrorFiles(i, r, known)
}

func validateMirrorArtifacts(i Inventory, r *os.Root) error {
	for _, a := range i.Artifacts {
		if err := requireRegular(r, a.CachePath); err != nil {
			return err
		}

		f, err := r.OpenFile(a.CachePath, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}

		st, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return err
		}

		if !st.Mode().IsRegular() {
			_ = f.Close()
			return fmt.Errorf("non-regular artifact %s", a.ID)
		}

		h := sha256.New()
		_, err = io.Copy(h, f)
		closeErr := f.Close()

		if err != nil {
			return err
		}

		if closeErr != nil {
			return closeErr
		}

		if hex.EncodeToString(h.Sum(nil)) != a.SHA256 {
			return fmt.Errorf("artifact checksum mismatch: %s", a.ID)
		}
	}

	return nil
}

func rejectUnknownMirrorFiles(i Inventory, r *os.Root, known map[string]bool) error {
	allowedDirs := map[string]bool{}

	for file := range known {
		for dir := filepath.ToSlash(filepath.Dir(file)); dir != "."; dir = filepath.ToSlash(filepath.Dir(dir)) {
			allowedDirs[dir] = true
		}
	}

	for _, im := range i.Images {
		err := fs.WalkDir(r.FS(), im.CachePath, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}

			if d.IsDir() {
				if !allowedDirs[p] {
					return fmt.Errorf("unknown mirror directory %s", p)
				}

				return nil
			}

			if !d.Type().IsRegular() || !known[p] {
				return fmt.Errorf("unknown or linked mirror file %s", p)
			}

			return nil
		})
		if err != nil {
			return err
		}
	}

	return nil
}

// PreviewPopulation verifies a warm generation or a cold local mirror without writes.
// A cold preview is advisory: another process may change the store afterwards.
func PreviewPopulation(
	ctx context.Context,
	root, mirror string,
	lock []byte,
) (digest string, warm bool, resultErr error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}

	if err := isolatedRoot(root, true); err != nil {
		return "", false, err
	}

	i, err := ReadInventory(lock)
	if err != nil {
		return "", false, err
	}

	if err := checkLocksDirectory(root); err != nil {
		return "", false, err
	}

	destination := i.Directory(root)

	st, err := os.Lstat(destination)
	if err == nil {
		if err := validatePopulationDirectory(st); err != nil {
			return "", false, err
		}

		lease, err := lockStore(ctx, root, false)
		if err != nil {
			return "", false, err
		}

		defer func() { _ = lease.Close() }()

		if err := verifyWarm(root, i); err != nil {
			return "", false, err
		}

		return destination, true, nil
	}

	if !os.IsNotExist(err) {
		return "", false, err
	}

	return previewColdPopulation(ctx, mirror, lock, destination)
}

func validatePopulationDirectory(st os.FileInfo) error {
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("existing generation is not a real directory")
	}

	return nil
}

func previewColdPopulation(
	ctx context.Context,
	mirror string,
	lock []byte,
	destination string,
) (path string, warm bool, resultErr error) {
	if mirror == "" {
		return "", false, fmt.Errorf("cold cache requires a local mirror")
	}

	if err := ValidateMirror(mirror, lock); err != nil {
		return "", false, err
	}

	if err := ctx.Err(); err != nil {
		return "", false, err
	}

	return destination, false, nil
}

func verifyWarm(root string, i Inventory) error {
	if err := rejectGenerationLinks(root, i.Digest); err != nil {
		return err
	}

	if problems := i.Verify(root); len(problems) != 0 {
		return fmt.Errorf("existing generation does not verify: %s", strings.Join(problems, "; "))
	}

	outer, err := os.OpenRoot(root)
	if err != nil {
		return err
	}

	defer func() { _ = outer.Close() }()

	generation, err := outer.OpenRoot(filepath.Join("locks", i.Digest))
	if err != nil {
		return err
	}

	defer func() { _ = generation.Close() }()

	if err = rejectExtraFiles(generation, i); err != nil {
		return fmt.Errorf("existing generation has unknown data: %w", err)
	}

	return nil
}
