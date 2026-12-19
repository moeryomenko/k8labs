// Command cache maintains the lock-keyed artifact cache.
package main

import (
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
		info, err := root.Lstat(part)
		if os.IsNotExist(err) {
			if err := root.Mkdir(part, 0o700); err != nil {
				_ = root.Close()
				return nil, err
			}
			info, err = root.Lstat(part)
		}
		if err != nil {
			_ = root.Close()
			return nil, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			_ = root.Close()
			return nil, errors.New("unsafe cache directory")
		}
		next, err := root.OpenRoot(part)
		if err != nil {
			_ = root.Close()
			return nil, err
		}
		opened, err := next.Stat(".")
		again, statErr := root.Lstat(part)
		if err != nil || statErr != nil || !again.IsDir() || !os.SameFile(info, opened) || !os.SameFile(info, again) {
			_ = next.Close()
			_ = root.Close()
			return nil, errors.New("cache directory changed while opening")
		}
		if err := root.Close(); err != nil {
			_ = next.Close()
			return nil, err
		}
		root = next
	}
	return root, nil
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
	if info, err := parent.Lstat(leaf); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("unsafe existing artifact")
		}
		f, e := parent.Open(leaf)
		if e != nil {
			return e
		}
		opened, e := f.Stat()
		if e != nil || !os.SameFile(info, opened) {
			_ = f.Close()
			return errors.New("cache artifact changed while opening")
		}
		h := sha256.New()
		_, e = io.Copy(h, f)
		_ = f.Close()
		if e == nil && hex.EncodeToString(h.Sum(nil)) == item.SHA256 {
			return nil
		}
	} else if !os.IsNotExist(err) {
		return err
	}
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
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(temp, h), io.LimitReader(response.Body, (64<<30)+1))
	if err == nil && n > 64<<30 {
		err = errors.New("artifact too large")
	}
	if err == nil && hex.EncodeToString(h.Sum(nil)) != item.SHA256 {
		err = fmt.Errorf("checksum mismatch downloading %s", item.ID)
	}
	if err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := parent.Rename(name, leaf); err != nil {
		return err
	}
	published = true
	return nil
}

func httpClient() *http.Client {
	return &http.Client{Timeout: 60 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 || r.URL.Scheme != "https" {
			return errors.New("unsafe download redirect")
		}
		return nil
	}}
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
		if err := checkedDir(filepath.Dir(target)); err != nil {
			return "", err
		}
		osName, arch, ok := strings.Cut(item.Platform, "/")
		if !ok {
			return "", errors.New("invalid image platform")
		}
		ref, hash, _ := strings.Cut(item.Reference, "@sha256:")
		if index := strings.LastIndex(ref, ":"); index > strings.LastIndex(ref, "/") {
			ref = ref[:index]
		}
		cmd := exec.CommandContext(
			ctx,
			"skopeo",
			"copy",
			"--override-os",
			osName,
			"--override-arch",
			arch,
			"docker://"+ref+"@sha256:"+hash,
			"oci:"+target+":"+item.ID,
		)
		out, e := cmd.CombinedOutput()
		if e != nil {
			return "", fmt.Errorf("skopeo copy %s: %w: %s", item.ID, e, out)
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

func writeCacheMetadata(inv store.Inventory, dir string, canonical []byte) error {
	root, err := openCheckedDir(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	type artifact struct {
		ID   string `json:"id"`
		Path string `json:"cache_path"`
		SHA  string `json:"sha256"`
		URL  string `json:"url"`
	}
	type image struct {
		ID        string `json:"id"`
		Path      string `json:"cache_path"`
		Reference string `json:"reference"`
		Digest    string `json:"manifest_digest"`
		Platform  string `json:"platform"`
	}
	aa := make([]artifact, 0, len(inv.Artifacts))
	images := make([]image, 0, len(inv.Images))
	var checks strings.Builder
	for _, a := range inv.Artifacts {
		aa = append(aa, artifact{a.ID, a.CachePath, a.SHA256, a.URL})
		fmt.Fprintf(&checks, "%s  %s\n", a.SHA256, a.CachePath)
	}
	for _, v := range inv.Images {
		ref, hash, _ := strings.Cut(v.Reference, "@")
		if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
			ref = ref[:i]
		}
		images = append(images, image{v.ID, v.CachePath, ref + "@" + hash, hash, v.Platform})
	}
	encode := func(v any) []byte { b, _ := json.MarshalIndent(v, "", "  "); return append(b, '\n') }
	files := []struct {
		name string
		data []byte
	}{{"lock.json", canonical}, {"checksums.txt", []byte(checks.String())}, {"artifacts.json", encode(aa)}, {"oci-images.json", encode(images)}, {"complete.json", encode(map[string]any{"schema_version": 1, "lock_sha256": inv.Digest, "artifact_count": len(aa), "oci_image_count": len(images)})}}
	for _, f := range files {
		if info, e := root.Lstat(f.name); e == nil && !info.Mode().IsRegular() {
			return errors.New("unsafe metadata path")
		} else if e != nil && !os.IsNotExist(e) {
			return e
		}
		tmp, name, e := createRootTemp(root, ".metadata-")
		if e != nil {
			return e
		}
		_, e = tmp.Write(f.data)
		if e == nil {
			e = tmp.Sync()
		}
		closeErr := tmp.Close()
		if e == nil {
			e = closeErr
		}
		if e == nil {
			e = root.Rename(name, f.name)
		}
		if e != nil {
			_ = root.Remove(name)
			return e
		}
	}
	return nil
}

func run() int {
	lock := flag.String("lock", "versions.lock.yaml", "lock file")
	root := flag.String("cache-root", "", "cache directory")
	check := flag.Bool("check", false, "verify cache")
	populateFlag := flag.Bool("populate", false, "populate cache")
	checkUpgrade := flag.Bool("check-upgrade-artifacts", false, "verify upgrade artifacts")
	populateUpgrade := flag.Bool("populate-upgrade-artifacts", false, "populate upgrade artifacts")
	write := flag.Bool("write-metadata", false, "write metadata after validating files")
	prune := flag.Bool("prune", false, "prune verified stale generations")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		return 2
	}
	raw, err := os.ReadFile(*lock)
	if err == nil {
		err = lockfile.Validate(raw)
	}
	var inv store.Inventory
	if err == nil {
		inv, err = store.ReadInventory(raw)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if *root == "" {
		base := os.Getenv("XDG_CACHE_HOME")
		if base == "" {
			home, e := os.UserHomeDir()
			if e != nil {
				fmt.Fprintln(os.Stderr, e)
				return 1
			}
			base = filepath.Join(home, ".cache")
		}
		*root = filepath.Join(base, "k8labs")
	}
	*root, err = filepath.Abs(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if os.Getenv("OFFLINE") == "1" && (*populateFlag || *populateUpgrade) {
		fmt.Fprintln(os.Stderr, "OFFLINE=1 forbids cache population from the network")
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	fail := func(e error) int { fmt.Fprintln(os.Stderr, e); return 1 }
	if *populateFlag {
		path, e := populate(ctx, *root, raw, inv)
		if e != nil {
			return fail(e)
		}
		fmt.Println(path)
	}
	if *populateUpgrade {
		items, e := upgradeInventory(raw)
		if e != nil {
			return fail(e)
		}
		dir := inv.Directory(*root)
		if e = checkedDir(dir); e != nil {
			return fail(e)
		}
		for _, item := range items {
			if e = download(ctx, httpClient(), dir, item); e != nil {
				return fail(e)
			}
		}
		fmt.Println(dir)
	} else if *write {
		if e := emitMetadata(*root, raw, inv); e != nil {
			return fail(e)
		}
		fmt.Println(inv.Directory(*root))
	}
	if *prune {
		removed, e := store.PruneContext(ctx, *root, inv.Digest, false)
		if e != nil {
			return fail(e)
		}
		for _, id := range removed {
			fmt.Println("removed", filepath.Join(*root, "locks", id))
		}
	}
	normal := *check || (!*write && !*prune && !*populateUpgrade && !*checkUpgrade)
	if normal {
		problems := inv.Verify(*root)
		if len(problems) > 0 {
			for _, p := range problems {
				fmt.Println("ERROR:", p)
			}
			return 1
		}
		fmt.Println("artifact cache ready:", inv.Directory(*root))
	}
	if *checkUpgrade {
		items, e := upgradeInventory(raw)
		if e != nil {
			return fail(e)
		}
		selected := store.Inventory{Digest: inv.Digest, Artifacts: items}
		problems := selected.VerifyArtifacts(*root)
		if len(problems) > 0 {
			for _, p := range problems {
				fmt.Println("ERROR:", p)
			}
			return 1
		}
		fmt.Println("guest upgrade artifacts ready:", inv.Directory(*root))
	}
	return 0
}
func main() { os.Exit(run()) }
