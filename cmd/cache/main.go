// Command cache maintains the lock-keyed artifact cache.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	store "github.com/moeryomenko/k8labs/internal/cache"
	"github.com/moeryomenko/k8labs/internal/lockfile"
)

type artifactWire struct {
	ID   string `json:"id"`
	Path string `json:"cache_path"`
	SHA  string `json:"sha256"`
	URL  string `json:"url"`
}

func upgradeInventory(raw []byte) ([]store.Artifact, error) {
	canonical, err := lockfile.Canonical(raw)
	if err != nil {
		return nil, err
	}

	var doc struct {
		Artifacts []artifactWire `json:"artifacts"`
		Guest     []artifactWire `json:"guest_upgrade_artifacts"`
		Matrix    []struct {
			Kubelet string `json:"kubelet_artifact"`
			Control string `json:"control_plane_artifact"`
			CRIO    string `json:"cri_o_artifact"`
		} `json:"kubernetes_upgrade_matrix"`
	}
	if err := json.Unmarshal(canonical, &doc); err != nil {
		return nil, err
	}

	byID := map[string]store.Artifact{}
	for _, a := range append(doc.Artifacts, doc.Guest...) {
		byID[a.ID] = store.Artifact{ID: a.ID, CachePath: a.Path, SHA256: a.SHA, URL: a.URL}
	}

	var items []store.Artifact

	seen := map[string]bool{}

	for _, stage := range doc.Matrix {
		for _, id := range []string{stage.Kubelet, stage.Control, stage.CRIO} {
			a, ok := byID[id]
			if !ok {
				return nil, fmt.Errorf("missing upgrade artifact: %s", id)
			}

			if !seen[id] {
				items = append(items, a)
				seen[id] = true
			}
		}
	}

	return items, nil
}

func openCheckedDir(path string) (*os.Root, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errors.New("absolute clean directory required")
	}

	rootPath := filepath.VolumeName(path) + string(filepath.Separator)

	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, err
	}

	for _, part := range strings.Split(strings.TrimPrefix(path, rootPath), string(filepath.Separator)) {
		if part == "" {
			continue
		}

		root, err = descendCheckedDir(root, part)
		if err != nil {
			return nil, err
		}
	}

	return root, nil
}

func descendCheckedDir(root *os.Root, part string) (*os.Root, error) {
	info, err := ensureCheckedDir(root, part)
	if err != nil {
		_ = root.Close()
		return nil, err
	}

	next, err := root.OpenRoot(part)
	if err != nil {
		_ = root.Close()
		return nil, err
	}

	if err := verifyOpenedDir(root, next, part, info); err != nil {
		_ = next.Close()
		_ = root.Close()

		return nil, err
	}

	if err := root.Close(); err != nil {
		_ = next.Close()
		return nil, err
	}

	return next, nil
}

func ensureCheckedDir(root *os.Root, part string) (os.FileInfo, error) {
	info, err := root.Lstat(part)
	if os.IsNotExist(err) {
		if err := root.Mkdir(part, 0o700); err != nil {
			return nil, err
		}

		info, err = root.Lstat(part)
	}

	if err != nil {
		return nil, err
	}

	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("unsafe cache directory")
	}

	return info, nil
}

func verifyOpenedDir(root, next *os.Root, part string, info os.FileInfo) error {
	opened, err := next.Stat(".")

	again, statErr := root.Lstat(part)
	if err != nil || statErr != nil || !again.IsDir() || !os.SameFile(info, opened) || !os.SameFile(info, again) {
		return errors.New("cache directory changed while opening")
	}

	return nil
}

func checkedDir(path string) error {
	root, err := openCheckedDir(path)
	if err != nil {
		return err
	}

	return root.Close()
}

func createRootTemp(root *os.Root, prefix string) (*os.File, string, error) {
	for range 10 {
		name := prefix + rand.Text()

		f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}

		return f, name, err
	}

	return nil, "", errors.New("cannot allocate temporary cache file")
}

func reuseExistingArtifact(parent *os.Root, leaf string, item store.Artifact) (bool, error) {
	info, err := parent.Lstat(leaf)
	if os.IsNotExist(err) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	if !info.Mode().IsRegular() {
		return false, errors.New("unsafe existing artifact")
	}

	f, err := parent.Open(leaf)
	if err != nil {
		return false, err
	}

	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		_ = f.Close()
		return false, errors.New("cache artifact changed while opening")
	}

	h := sha256.New()
	_, copyErr := io.Copy(h, f)
	_ = f.Close()

	if copyErr == nil && hex.EncodeToString(h.Sum(nil)) == item.SHA256 {
		return true, nil
	}

	return false, nil
}

func download(ctx context.Context, client *http.Client, dir string, item store.Artifact) (result error) {
	dest := filepath.Join(dir, filepath.FromSlash(item.CachePath))
	if !strings.HasPrefix(dest, dir+string(filepath.Separator)) {
		return errors.New("invalid artifact path")
	}

	parent, err := openCheckedDir(filepath.Dir(dest))
	if err != nil {
		return err
	}

	defer func() {
		if e := parent.Close(); e != nil {
			result = errors.Join(result, e)
		}
	}()

	leaf := filepath.Base(dest)

	reused, err := reuseExistingArtifact(parent, leaf, item)
	if err != nil {
		return err
	}

	if reused {
		return nil
	}

	return fetchArtifact(ctx, client, parent, leaf, item)
}

func fetchArtifact(
	ctx context.Context,
	client *http.Client,
	parent *os.Root,
	leaf string,
	item store.Artifact,
) (result error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, item.URL, http.NoBody)
	if err != nil {
		return err
	}

	response, err := client.Do(request)
	if err != nil {
		return err
	}

	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", item.ID, response.Status)
	}

	temp, name, err := createRootTemp(parent, ".download-")
	if err != nil {
		return err
	}

	published := false
	defer func() {
		if !published {
			if e := parent.Remove(name); e != nil && !errors.Is(e, os.ErrNotExist) {
				result = errors.Join(result, e)
			}
		}
	}()

	if err := downloadTempArtifact(parent, leaf, name, temp, response.Body, item); err != nil {
		return err
	}

	published = true

	return nil
}

func downloadTempArtifact(
	parent *os.Root,
	leaf, name string,
	temp *os.File,
	body io.Reader,
	item store.Artifact,
) error {
	err := copyAndSyncArtifact(temp, body, item)

	closeErr := temp.Close()
	if err == nil {
		err = closeErr
	}

	if err != nil {
		return err
	}

	return parent.Rename(name, leaf)
}

func copyAndSyncArtifact(temp *os.File, body io.Reader, item store.Artifact) error {
	h := sha256.New()

	n, err := io.Copy(io.MultiWriter(temp, h), io.LimitReader(body, (64<<30)+1))
	if err == nil && n > 64<<30 {
		err = errors.New("artifact too large")
	}

	if err == nil && hex.EncodeToString(h.Sum(nil)) != item.SHA256 {
		err = fmt.Errorf("checksum mismatch downloading %s", item.ID)
	}

	if err == nil {
		err = temp.Sync()
	}

	return err
}

func httpClient() *http.Client {
	return &http.Client{Timeout: 60 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 || r.URL.Scheme != "https" {
			return errors.New("unsafe download redirect")
		}

		return nil
	}}
}

func validOCIDigest(value string) bool {
	if len(value) != 64 || strings.ToLower(value) != value {
		return false
	}

	_, err := hex.DecodeString(value)

	return err == nil
}

func ociCopyArgs(item store.Image, target string) ([]string, error) {
	osName, arch := item.OS(), item.Architecture()
	if osName == "" || arch == "" || strings.Contains(arch, "/") {
		return nil, errors.New("invalid image platform")
	}

	repository, digest, ok := strings.Cut(item.Reference, "@sha256:")
	if !ok || !validOCIDigest(digest) {
		return nil, errors.New("invalid image reference")
	}

	if colon := strings.LastIndex(repository, ":"); colon > strings.LastIndex(repository, "/") {
		repository = repository[:colon]
	}

	if repository == "" {
		return nil, errors.New("invalid image reference")
	}

	return []string{
		"copy",
		"--override-os",
		osName,
		"--override-arch",
		arch,
		"docker://" + repository + "@sha256:" + digest,
		"oci:" + target + ":" + item.ID,
	}, nil
}

func populate(ctx context.Context, root string, raw []byte, inv store.Inventory) (string, error) {
	mirror, err := os.MkdirTemp("", "k8labs-cache-mirror-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(mirror) }()

	client := httpClient()
	for _, item := range inv.Artifacts {
		if err := download(ctx, client, mirror, item); err != nil {
			return "", err
		}
	}

	for _, item := range inv.Images {
		target := filepath.Join(mirror, item.CachePath)
		if err := checkedDir(target); err != nil {
			return "", err
		}

		args, err := ociCopyArgs(item, target)
		if err != nil {
			return "", err
		}

		cmd := exec.CommandContext(ctx, "skopeo", args...)

		out, e := cmd.CombinedOutput()
		if e != nil {
			if errors.Is(e, exec.ErrNotFound) {
				return "", errors.New("required command not found: skopeo")
			}

			detail := strings.TrimSpace(string(out))
			if detail == "" {
				detail = e.Error()
			}

			return "", fmt.Errorf("command failed (skopeo %s): %s", strings.Join(args, " "), detail)
		}
	}

	return store.PopulateContext(ctx, root, mirror, raw)
}

func emitMetadata(root string, raw []byte, inv store.Inventory) error {
	dir := inv.Directory(root)
	if err := store.ValidateMirror(dir, raw); err != nil {
		return err
	}

	canonical, err := lockfile.Canonical(raw)
	if err != nil {
		return err
	}

	return writeCacheMetadata(inv, dir, canonical)
}

type metadataArtifact struct {
	ID   string `json:"id"`
	Path string `json:"cache_path"`
	SHA  string `json:"sha256"`
	URL  string `json:"url"`
}

type metadataImage struct {
	ID        string `json:"id"`
	Path      string `json:"cache_path"`
	Reference string `json:"reference"`
	Digest    string `json:"manifest_digest"`
	Platform  string `json:"platform"`
}

type metadataFile struct {
	name string
	data []byte
}

type metadataComplete struct {
	Schema    int    `json:"schema_version"`
	LockSHA   string `json:"lock_sha256"`
	Artifacts int    `json:"artifact_count"`
	Images    int    `json:"oci_image_count"`
}

func encodeMetadataJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer

	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")

	if err := encoder.Encode(value); err != nil {
		return nil, err
	}

	return buffer.Bytes(), nil
}

func metadataPayload(inv store.Inventory, canonical []byte) ([]metadataFile, error) {
	aa := make([]metadataArtifact, 0, len(inv.Artifacts))
	images := make([]metadataImage, 0, len(inv.Images))

	var checks strings.Builder

	for _, a := range inv.Artifacts {
		aa = append(aa, metadataArtifact{a.ID, a.CachePath, a.SHA256, a.URL})
		fmt.Fprintf(&checks, "%s  %s\n", a.SHA256, a.CachePath)
	}

	for _, v := range inv.Images {
		ref, hash, _ := strings.Cut(v.Reference, "@")
		if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
			ref = ref[:i]
		}

		images = append(images, metadataImage{v.ID, v.CachePath, ref + "@" + hash, hash, v.Platform})
	}

	artifactsData, err := encodeMetadataJSON(aa)
	if err != nil {
		return nil, err
	}

	imagesData, err := encodeMetadataJSON(images)
	if err != nil {
		return nil, err
	}

	completeData, err := encodeMetadataJSON(metadataComplete{
		Schema:    1,
		LockSHA:   inv.Digest,
		Artifacts: len(aa),
		Images:    len(images),
	})
	if err != nil {
		return nil, err
	}

	return []metadataFile{
		{"lock.json", canonical},
		{"checksums.txt", []byte(checks.String())},
		{"artifacts.json", artifactsData},
		{"oci-images.json", imagesData},
		{"complete.json", completeData},
	}, nil
}

func checkMetadataTarget(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if err == nil && !info.Mode().IsRegular() {
		return errors.New("unsafe metadata path")
	}

	if err != nil && !os.IsNotExist(err) {
		return err
	}

	return nil
}

func writeAndCloseMetadata(tmp *os.File, data []byte) error {
	_, err := tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}

	closeErr := tmp.Close()
	if err == nil {
		err = closeErr
	}

	return err
}

func writeMetadataFile(root *os.Root, f metadataFile) error {
	if err := checkMetadataTarget(root, f.name); err != nil {
		return err
	}

	tmp, name, err := createRootTemp(root, ".metadata-")
	if err != nil {
		return err
	}

	err = writeAndCloseMetadata(tmp, f.data)
	if err == nil {
		err = root.Rename(name, f.name)
	}

	if err != nil {
		_ = root.Remove(name)
		return err
	}

	return nil
}

func writeCacheMetadata(inv store.Inventory, dir string, canonical []byte) error {
	root, err := openCheckedDir(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	files, err := metadataPayload(inv, canonical)
	if err != nil {
		return err
	}

	for _, f := range files {
		if err := writeMetadataFile(root, f); err != nil {
			return err
		}
	}

	return nil
}

type cacheOptions struct {
	lock, root                                                   string
	check, populate, checkUpgrade, populateUpgrade, write, prune bool
}

func parseCacheOptions() cacheOptions {
	lock := flag.String("lock", "versions.lock.yaml", "lock file")
	root := flag.String("cache-root", "", "cache directory")
	check := flag.Bool("check", false, "verify cache")
	populateFlag := flag.Bool("populate", false, "populate cache")
	checkUpgrade := flag.Bool("check-upgrade-artifacts", false, "verify upgrade artifacts")
	populateUpgrade := flag.Bool("populate-upgrade-artifacts", false, "populate upgrade artifacts")
	write := flag.Bool("write-metadata", false, "write metadata after validating files")
	prune := flag.Bool("prune", false, "prune verified stale generations")

	flag.Parse()

	return cacheOptions{
		lock:            *lock,
		root:            *root,
		check:           *check,
		populate:        *populateFlag,
		checkUpgrade:    *checkUpgrade,
		populateUpgrade: *populateUpgrade,
		write:           *write,
		prune:           *prune,
	}
}

func loadInventory(lock string) ([]byte, store.Inventory, error) {
	raw, err := os.ReadFile(lock)
	if err == nil {
		err = lockfile.Validate(raw)
	}

	var inv store.Inventory
	if err == nil {
		inv, err = store.ReadInventory(raw)
	}

	if err != nil {
		return nil, store.Inventory{}, err
	}

	return raw, inv, nil
}

func resolveCacheRoot(root string) (string, error) {
	if root == "" {
		base := os.Getenv("XDG_CACHE_HOME")
		if base == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", err
			}

			base = filepath.Join(home, ".cache")
		}

		root = filepath.Join(base, "k8labs")
	}

	return filepath.Abs(root)
}

func offlineForbidden(opts cacheOptions) bool {
	return os.Getenv("OFFLINE") == "1" && (opts.populate || opts.populateUpgrade)
}

func applyCacheOperations(ctx context.Context, root string, raw []byte, inv store.Inventory, opts cacheOptions) error {
	if err := applyPopulation(ctx, root, raw, inv, opts); err != nil {
		return err
	}

	return pruneCache(ctx, root, inv, opts)
}

func applyPopulation(ctx context.Context, root string, raw []byte, inv store.Inventory, opts cacheOptions) error {
	if opts.populate {
		path, err := populate(ctx, root, raw, inv)
		if err != nil {
			return err
		}

		fmt.Println(path)
	}

	if opts.populateUpgrade {
		return populateUpgradeArtifacts(ctx, root, raw, inv)
	}

	if opts.write {
		if err := emitMetadata(root, raw, inv); err != nil {
			return err
		}

		fmt.Println(inv.Directory(root))
	}

	return nil
}

func populateUpgradeArtifacts(ctx context.Context, root string, raw []byte, inv store.Inventory) error {
	items, err := upgradeInventory(raw)
	if err != nil {
		return err
	}

	dir := inv.Directory(root)
	if err := checkedDir(dir); err != nil {
		return err
	}

	for _, item := range items {
		if err := download(ctx, httpClient(), dir, item); err != nil {
			return err
		}
	}

	fmt.Println(dir)

	return nil
}

func pruneCache(ctx context.Context, root string, inv store.Inventory, opts cacheOptions) error {
	if !opts.prune {
		return nil
	}

	removed, err := store.PruneContext(ctx, root, inv.Digest, false)
	if err != nil {
		return err
	}

	for _, id := range removed {
		fmt.Println("removed", filepath.Join(root, "locks", id))
	}

	return nil
}

func normalCheckEnabled(opts cacheOptions) bool {
	return opts.check || (!opts.write && !opts.prune && !opts.populateUpgrade && !opts.checkUpgrade)
}

func printProblems(problems []string) {
	for _, p := range problems {
		fmt.Println("ERROR:", p)
	}
}

func verifyNormalCache(root string, inv store.Inventory) bool {
	problems := inv.Verify(root)
	if len(problems) > 0 {
		printProblems(problems)
		return false
	}

	fmt.Println("artifact cache ready:", inv.Directory(root))

	return true
}

func verifyUpgradeCache(root string, raw []byte, inv store.Inventory) (bool, error) {
	items, err := upgradeInventory(raw)
	if err != nil {
		return false, err
	}

	selected := store.Inventory{Digest: inv.Digest, Artifacts: items}

	problems := selected.VerifyArtifacts(root)
	if len(problems) > 0 {
		printProblems(problems)
		return false, nil
	}

	fmt.Println("guest upgrade artifacts ready:", inv.Directory(root))

	return true, nil
}

func verifyCache(root string, raw []byte, inv store.Inventory, opts cacheOptions) int {
	if normalCheckEnabled(opts) && !verifyNormalCache(root, inv) {
		return 1
	}

	if opts.checkUpgrade {
		ok, err := verifyUpgradeCache(root, raw, inv)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}

		if !ok {
			return 1
		}
	}

	return 0
}

func executeCache(opts cacheOptions, root string, raw []byte, inv store.Inventory) int {
	if offlineForbidden(opts) {
		fmt.Fprintln(os.Stderr, "OFFLINE=1 forbids cache population from the network")
		return 2
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()

	if err := applyCacheOperations(ctx, root, raw, inv, opts); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	return verifyCache(root, raw, inv, opts)
}

func run() int {
	opts := parseCacheOptions()

	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		return 2
	}

	raw, inv, err := loadInventory(opts.lock)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}

	root, err := resolveCacheRoot(opts.root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	return executeCache(opts, root, raw, inv)
}
func main() { os.Exit(run()) }
