// Command load-management-images imports verified locked OCI layouts.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/moeryomenko/k8labs/internal/cache"
	"github.com/moeryomenko/k8labs/internal/lockfile"
)

type values []string

func (v *values) String() string     { return strings.Join(*v, ",") }
func (v *values) Set(s string) error { *v = append(*v, s); return nil }

type runner func(context.Context, ...string) ([]byte, error)

func normalizeImageID(raw string) (string, error) {
	value := strings.TrimSpace(raw)

	value = strings.TrimPrefix(value, "sha256:")
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(value) {
		return "", errors.New("invalid imported image identity")
	}

	return "sha256:" + value, nil
}

func normalized(reference string) (repositoryName, digest string, resultErr error) {
	repository, hash, ok := strings.Cut(reference, "@sha256:")
	if !ok || len(hash) != 64 {
		return "", "", errors.New("invalid image reference")
	}

	if colon := strings.LastIndex(repository, ":"); colon > strings.LastIndex(repository, "/") {
		repository = repository[:colon]
	}

	if repository == "" {
		return "", "", errors.New("invalid image repository")
	}

	return repository + "@sha256:" + hash, repository + ":sha256-" + hash, nil
}

func importImages(
	ctx context.Context,
	inv cache.Inventory,
	root string,
	ids []string,
	kind string,
	execute runner,
) error {
	problems := inv.Verify(root)
	if len(problems) > 0 {
		return fmt.Errorf("verified image cache required: %s", strings.Join(problems, "; "))
	}

	requested := map[string]bool{}
	if err := selectRequestedImages(inv, ids, requested); err != nil {
		return err
	}

	if execute == nil {
		return errors.New("missing image command runner")
	}

	for _, image := range inv.Images {
		if !requested[image.ID] {
			continue
		}

		if err := importImage(ctx, inv, root, image, kind, execute); err != nil {
			return err
		}
	}

	return nil
}

func importImage(
	ctx context.Context,
	inv cache.Inventory,
	root string,
	image cache.Image,
	kind string,
	execute runner,
) error {
	reference, staging, err := normalized(image.Reference)
	if err != nil {
		return err
	}

	if err := copyLockedImage(ctx, inv, root, image, reference, execute); err != nil {
		return err
	}

	if kind == "" {
		return nil
	}

	return loadImageIntoKind(ctx, reference, staging, kind, execute)
}

func copyLockedImage(
	ctx context.Context,
	inv cache.Inventory,
	root string,
	image cache.Image,
	reference string,
	execute runner,
) error {
	layout := filepath.Join(inv.Directory(root), image.CachePath)
	if _, err := execute(ctx, "skopeo", "copy", "oci:"+layout+":"+image.ID, "containers-storage:"+reference); err != nil {
		return err
	}

	out, err := execute(ctx, "podman", commandImage, "inspect", "--format", "{{json .RepoDigests}}", reference)
	if err != nil {
		return err
	}

	var digests []string
	if err := json.Unmarshal(out, &digests); err != nil {
		return fmt.Errorf("invalid Podman image digests: %w", err)
	}

	_, hash, _ := strings.Cut(reference, "@")
	if !hasImageDigest(digests, hash) {
		return fmt.Errorf("locked image digest was not preserved by Podman import for %s", reference)
	}

	return nil
}

func hasImageDigest(digests []string, hash string) bool {
	for _, d := range digests {
		if strings.HasSuffix(d, "@"+hash) {
			return true
		}
	}

	return false
}

func loadImageIntoKind(ctx context.Context, reference, staging, kind string, execute runner) error {
	nonce, err := stagingNonce()
	if err != nil {
		return err
	}

	staging += "-" + nonce
	if err := requireStagingTagAbsent(ctx, staging, execute); err != nil {
		return err
	}

	originalID, err := inspectImageID(ctx, execute, reference)
	if err != nil {
		return err
	}

	if _, err := execute(ctx, "podman", "tag", reference, staging); err != nil {
		return err
	}

	_, loadErr := execute(ctx, "kind", "load", "docker-image", "--name", kind, staging)

	untagErr := untagStagingTag(ctx, reference, staging, originalID, execute)
	if loadErr != nil || untagErr != nil {
		return errors.Join(loadErr, untagErr)
	}

	return nil
}

func stagingNonce() (string, error) {
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}

	return hex.EncodeToString(nonce[:]), nil
}

func requireStagingTagAbsent(ctx context.Context, staging string, execute runner) error {
	_, existsErr := execute(ctx, "podman", commandImage, "exists", staging)
	if existsErr == nil {
		return fmt.Errorf("staging tag already exists: %s", staging)
	}

	var code interface{ ExitCode() int }
	if !errors.As(existsErr, &code) || code.ExitCode() != 1 {
		return fmt.Errorf("cannot check staging tag: %w", existsErr)
	}

	return nil
}

func inspectImageID(ctx context.Context, execute runner, reference string) (string, error) {
	idBytes, err := execute(ctx, "podman", commandImage, "inspect", "--format", "{{.Id}}", reference)
	if err != nil {
		return "", err
	}

	originalID, err := normalizeImageID(string(idBytes))
	if err != nil {
		return "", err
	}

	return originalID, nil
}

func untagStagingTag(
	ctx context.Context,
	reference, staging, originalID string,
	execute runner,
) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	observed, inspectErr := execute(cleanup, "podman", commandImage, "inspect", "--format", "{{.Id}}", staging)

	var untagErr error
	if inspectErr != nil {
		untagErr = fmt.Errorf("cannot verify temporary staging tag: %w", inspectErr)
	} else if observedID, e := normalizeImageID(string(observed)); e != nil || observedID != originalID {
		untagErr = errors.New("temporary staging tag changed; refusing removal")
	} else {
		_, untagErr = execute(cleanup, "podman", "untag", reference, staging)
	}

	cancel()

	return untagErr
}

func selectRequestedImages(inv cache.Inventory, ids []string, requested map[string]bool) error {
	for _, id := range ids {
		requested[id] = true
	}

	if len(ids) == 0 {
		for _, image := range inv.Images {
			requested[image.ID] = true
		}
	}

	for id := range requested {
		found := false

		for _, image := range inv.Images {
			if image.ID == id {
				found = true
			}
		}

		if !found {
			return fmt.Errorf("unknown locked OCI image: %s", id)
		}
	}

	return nil
}

// stderr is untrusted and may contain credentials; report only fixed categories.
func diagnostic(err error) string {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return ""
	}

	text := strings.ToLower(string(exit.Stderr))
	for _, item := range []struct{ pattern, label string }{{"permission denied", "permission denied"}, {"no such image", "image not found"}, {"image not known", "image not found"}, {"connection refused", "connection refused"}, {"context deadline exceeded", "deadline exceeded"}} {
		if strings.Contains(text, item.pattern) {
			return item.label
		}
	}

	return "command failed"
}

func main() {
	lock := flag.String("lock", "versions.lock.yaml", "lock file")
	root := flag.String("cache-root", "", "cache directory")
	kind := flag.String("kind-name", "", "optional Kind cluster")

	var ids values
	flag.Var(&ids, "image-id", "locked image ID, may repeat")
	flag.Parse()

	if *root == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "--cache-root is required")
		os.Exit(2)
	}

	raw, err := os.ReadFile(*lock)
	if err == nil {
		err = lockfile.Validate(raw)
	}

	var inv cache.Inventory
	if err == nil {
		inv, err = cache.ReadInventory(raw)
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)

	err = func() error {
		defer cancel()

		return importImages(ctx, inv, *root, ids, *kind, func(ctx context.Context, args ...string) ([]byte, error) {
			if len(args) == 0 {
				return nil, errors.New("missing image command")
			}

			switch args[0] {
			case "skopeo", "podman", "kind":
			default:
				return nil, errors.New("unexpected image command")
			}
			// #nosec G204 -- The executable is allowlisted; arguments are passed directly without a shell.
			cmd := exec.CommandContext(ctx, args[0], args[1:]...)

			out, e := cmd.Output()
			if e != nil {
				return nil, fmt.Errorf("%s: %w (%s)", args[0], e, diagnostic(e))
			}

			return out, nil
		})
	}()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
