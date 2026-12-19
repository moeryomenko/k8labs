package cache

import (
	"context"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// Prune deletes only complete verified stale generations in an explicit root.
// Unknown, incomplete, linked, or corrupt entries block the entire operation.
func Prune(root, active string, dry bool) ([]string, error) {
	return PruneContext(context.Background(), root, active, dry)
}

func PruneContext(ctx context.Context, root, active string, dry bool) ([]string, error) {
	if err := validatePruneRequest(ctx, root, active); err != nil {
		return nil, err
	}

	r, err := os.OpenRoot(root)
	if os.IsNotExist(err) {
		return []string{}, nil
	}

	if err != nil {
		return nil, err
	}

	return pruneUnderLease(ctx, root, active, dry, r)
}

func pruneUnderLease(ctx context.Context, root, active string, dry bool, r *os.Root) ([]string, error) {
	defer func() { _ = r.Close() }()

	hasStore, err := hasStoreEntries(r)
	if err != nil {
		return nil, err
	}

	if !hasStore {
		return []string{}, nil
	}

	release, err := acquirePruneLease(ctx, root, dry)
	if err != nil {
		return nil, err
	}
	defer release()

	present, err := locksDirectoryPresent(r)
	if err != nil || !present {
		return []string{}, err
	}

	locks, err := r.OpenRoot("locks")
	if os.IsNotExist(err) {
		return []string{}, nil
	}

	if err != nil {
		return nil, err
	}

	return pruneLockedGenerations(ctx, root, active, dry, locks)
}

func hasStoreEntries(r *os.Root) (bool, error) {
	for _, name := range []string{"locks", ".populate.lock"} {
		_, err := r.Lstat(name)
		if err == nil {
			return true, nil
		}

		if !os.IsNotExist(err) {
			return false, err
		}
	}

	return false, nil
}

func acquirePruneLease(ctx context.Context, root string, dry bool) (func(), error) {
	lease, err := lockStore(ctx, root, !dry)
	if err != nil {
		if dry && os.IsNotExist(err) {
			return func() {}, nil
		}

		return nil, err
	}

	return func() { _ = lease.Close() }, nil
}

func locksDirectoryPresent(r *os.Root) (bool, error) {
	stLocks, err := r.Lstat("locks")
	if os.IsNotExist(err) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	if err := validateLockDirectory(stLocks); err != nil {
		return false, err
	}

	return true, nil
}

func validateLockDirectory(stLocks os.FileInfo) error {
	if !stLocks.IsDir() || stLocks.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("cache locks is not a real directory")
	}

	return nil
}

func pruneLockedGenerations(ctx context.Context, root, active string, dry bool, locks *os.Root) ([]string, error) {
	defer func() { _ = locks.Close() }()

	dir, err := locks.Open(".")
	if err != nil {
		return nil, err
	}

	entries, err := dir.ReadDir(-1)
	_ = dir.Close()

	if err != nil {
		return nil, err
	}

	candidates := []string{}

	for _, e := range entries {
		id := e.Name()
		if id == active {
			if !e.IsDir() || e.Type()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("active cache generation is not a real directory")
			}

			continue
		}

		if err := inspectPruneCandidate(root, locks, e, id); err != nil {
			return nil, err
		}

		candidates = append(candidates, id)
	}

	return pruneGenerations(ctx, dry, locks, candidates)
}

func inspectPruneCandidate(root string, locks *os.Root, e os.DirEntry, id string) error {
	if !e.IsDir() || len(id) != 64 {
		return fmt.Errorf("unknown cache generation %q", id)
	}

	if _, err := hex.DecodeString(id); err != nil {
		return fmt.Errorf("invalid cache generation %q", id)
	}

	b, err := readFile(locks, filepath.Join(id, "lock.json"))
	if err != nil {
		return err
	}

	inv, err := ReadInventory(b)
	if err != nil || inv.Digest != id {
		return fmt.Errorf("unverified generation %s", id)
	}

	if problems := inv.Verify(root); len(problems) != 0 {
		return fmt.Errorf("unverified generation %s: %v", id, problems)
	}

	generation, err := locks.OpenRoot(id)
	if err != nil {
		return err
	}

	err = rejectExtraFiles(generation, inv)
	_ = generation.Close()

	if err != nil {
		return fmt.Errorf("unsafe generation %s: %w", id, err)
	}

	return nil
}

func validatePruneRequest(ctx context.Context, root, active string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if !filepath.IsAbs(root) || len(active) != 64 || strings.ToLower(active) != active {
		return fmt.Errorf("invalid cache root or active digest")
	}

	if _, err := hex.DecodeString(active); err != nil {
		return err
	}

	if err := isolatedRoot(root, true); err != nil {
		return err
	}

	return nil
}

func pruneGenerations(ctx context.Context, dry bool, locks *os.Root, candidates []string) ([]string, error) {
	sort.Strings(candidates)

	if !dry {
		for _, id := range candidates {
			if err := ctx.Err(); err != nil {
				return nil, err
			}

			if err := removeKnownGeneration(locks, id); err != nil {
				return nil, err
			}
		}

		f, err := locks.Open(".")
		if err != nil {
			return nil, err
		}

		err = f.Sync()
		_ = f.Close()

		if err != nil {
			return nil, err
		}
	}

	return candidates, nil
}

// knownFiles reconstructs the exact files represented by metadata and OCI
// descriptors. Pruning must never remove a user's extra file or unknown blob.
func knownFiles(r *os.Root, inv Inventory) (map[string]bool, error) {
	known := map[string]bool{
		"lock.json":       true,
		"artifacts.json":  true,
		"oci-images.json": true,
		"checksums.txt":   true,
		"complete.json":   true,
	}
	for _, a := range inv.Artifacts {
		known[filepath.ToSlash(a.CachePath)] = true
	}

	for _, im := range inv.Images {
		base := filepath.ToSlash(im.CachePath)
		known[path.Join(base, "oci-layout")] = true
		known[path.Join(base, "index.json")] = true

		var index struct {
			Manifests []struct {
				Digest string `json:"digest"`
			} `json:"manifests"`
		}
		if err := readJSON(r, path.Join(base, "index.json"), &index); err != nil || len(index.Manifests) != 1 {
			return nil, fmt.Errorf("invalid OCI index")
		}

		blobPath := func(digest string) (string, error) {
			hexDigest, ok := strings.CutPrefix(digest, "sha256:")
			if !ok || len(hexDigest) != 64 {
				return "", fmt.Errorf("invalid OCI digest")
			}

			if _, err := hex.DecodeString(hexDigest); err != nil {
				return "", err
			}

			return path.Join(base, "blobs/sha256", hexDigest), nil
		}

		mPath, err := blobPath(index.Manifests[0].Digest)
		if err != nil {
			return nil, err
		}

		if err := collectManifestBlobs(r, known, blobPath, mPath); err != nil {
			return nil, err
		}
	}

	return known, nil
}

func collectManifestBlobs(
	r *os.Root,
	known map[string]bool,
	blobPath func(digest string) (string, error),
	mPath string,
) error {
	known[mPath] = true

	var manifest struct {
		Config struct {
			Digest string `json:"digest"`
		} `json:"config"`
		Layers []struct {
			Digest string `json:"digest"`
		} `json:"layers"`
	}
	if err := readJSON(r, mPath, &manifest); err != nil {
		return err
	}

	config, err := blobPath(manifest.Config.Digest)
	if err != nil {
		return err
	}

	known[config] = true

	for _, l := range manifest.Layers {
		p, err := blobPath(l.Digest)
		if err != nil {
			return err
		}

		known[p] = true
	}

	return nil
}

func rejectExtraFiles(r *os.Root, inv Inventory) error {
	known, err := knownFiles(r, inv)
	if err != nil {
		return err
	}

	allowedDirs := map[string]bool{".": true}

	for file := range known {
		for dir := path.Dir(file); dir != "."; dir = path.Dir(dir) {
			allowedDirs[dir] = true
		}
	}

	return fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			if !allowedDirs[p] {
				return fmt.Errorf("unrecognized directory %s", p)
			}

			return nil
		}

		if !d.Type().IsRegular() || !known[p] {
			return fmt.Errorf("unrecognized cache file %s", p)
		}

		return nil
	})
}

// removeKnownGeneration unlinks only declared files and empty directories;
// it never recursively deletes an unrecognized file that appears concurrently.
func removeKnownGeneration(locks *os.Root, id string) error {
	r, err := locks.OpenRoot(id)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()

	data, err := readFile(r, "lock.json")
	if err != nil {
		return err
	}

	inv, err := ReadInventory(data)
	if err != nil {
		return err
	}

	known, err := knownFiles(r, inv)
	if err != nil {
		return err
	}

	if err := rejectExtraFiles(r, inv); err != nil {
		return err
	}

	if err := removeGenerationFiles(r, known); err != nil {
		return err
	}

	return locks.Remove(id)
}

func removeGenerationFiles(r *os.Root, known map[string]bool) error {
	dirs := map[string]bool{}

	for file := range known {
		if err := r.Remove(file); err != nil {
			return err
		}

		for dir := path.Dir(file); dir != "."; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}

	order := make([]string, 0, len(dirs))
	for dir := range dirs {
		order = append(order, dir)
	}

	sort.Slice(order, func(i, j int) bool { return len(order[i]) > len(order[j]) })

	for _, dir := range order {
		if err := r.Remove(dir); err != nil {
			return err
		}
	}

	return nil
}
