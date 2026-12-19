package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"
)

// VerifyStaged validates a private CAPH staging manifest and its complete set of
// referenced files without writes. The caller must fence concurrent replacement
// throughout this check and any subsequent use of the staged artifacts.
func VerifyStaged(ctx context.Context, stateDir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if !filepath.IsAbs(stateDir) || filepath.Clean(stateDir) != stateDir || stateDir == "/" {
		return errors.New("invalid staging root")
	}

	resolved, err := filepath.EvalSymlinks(stateDir)
	if err != nil {
		return err
	}

	if resolved != stateDir {
		return errors.New("staging root contains a link")
	}

	fd, err := syscall.Open(stateDir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}

	root := os.NewFile(uintptr(fd), stateDir)
	defer func() { _ = root.Close() }()

	manifest, err := openStaged(int(root.Fd()), "manifest.json", false)
	if err != nil {
		return err
	}

	defer func() { _ = manifest.Close() }()

	info, err := manifest.Stat()
	if err != nil {
		return err
	}

	return verifyStagedManifest(ctx, stateDir, root, manifest, info)
}

func verifyStagedManifest(ctx context.Context, stateDir string, root, manifest *os.File, info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int64(stat.Uid) != int64(os.Geteuid()) || info.Mode().Perm()&0o077 != 0 {
		return errors.New("manifest must be private and owned by the caller")
	}

	data, err := io.ReadAll(io.LimitReader(manifest, (1<<20)+1))
	if err != nil {
		return err
	}

	afterManifest, err := manifest.Stat()
	if err != nil {
		return err
	}

	if err := validateManifestBytes(info, data, afterManifest); err != nil {
		return err
	}

	parsed, err := ReadManifest(bytes.NewReader(data))
	if err != nil {
		return err
	}

	images, err := openStaged(int(root.Fd()), "images", true)
	if err != nil {
		return err
	}

	defer func() { _ = images.Close() }()

	firmware, err := openStaged(int(root.Fd()), "firmware", true)
	if err != nil {
		return err
	}

	return verifyStagedImages(ctx, stateDir, parsed, images, firmware)
}

func verifyStagedImages(ctx context.Context, stateDir string, parsed Manifest, images, firmware *os.File) error {
	defer func() { _ = firmware.Close() }()

	for key, entry := range parsed.Images {
		const prefix = "/host-state/images/"
		if !strings.HasPrefix(key, prefix) {
			return fmt.Errorf("invalid image key %q", key)
		}

		name := strings.TrimPrefix(key, prefix)
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
			return fmt.Errorf("invalid image key %q", key)
		}

		if entry.Path != filepath.Join(stateDir, "images", name) {
			return fmt.Errorf("image path does not match key %q", key)
		}

		if err := verifyStagedFile(ctx, int(images.Fd()), name, entry.SHA256); err != nil {
			return fmt.Errorf("image %q: %w", key, err)
		}
	}

	if parsed.Firmware.Path != filepath.Join(stateDir, "firmware", "CLOUDHV.fd") {
		return errors.New("invalid firmware path")
	}

	return verifyStagedFile(ctx, int(firmware.Fd()), "CLOUDHV.fd", parsed.Firmware.SHA256)
}

func validateManifestBytes(info os.FileInfo, data []byte, afterManifest os.FileInfo) error {
	if info.Size() != afterManifest.Size() || !info.ModTime().Equal(afterManifest.ModTime()) {
		return errors.New("manifest changed while read")
	}

	if len(data) == 0 || len(data) > 1<<20 || !utf8.Valid(data) {
		return errors.New("invalid manifest size or encoding")
	}

	if err := rejectDuplicateJSON(data); err != nil {
		return err
	}

	if err := canonicalManifestKeys(data); err != nil {
		return err
	}

	return nil
}

func openStaged(dir int, name string, directory bool) (*os.File, error) {
	flags := syscall.O_RDONLY | syscall.O_CLOEXEC | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	if directory {
		flags |= syscall.O_DIRECTORY
	}

	fd, err := syscall.Openat(dir, name, flags, 0)
	if err != nil {
		return nil, err
	}

	f := os.NewFile(uintptr(fd), name)

	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}

	if directory {
		if !info.IsDir() {
			_ = f.Close()
			return nil, errors.New("staging path is not a directory")
		}
	} else {
		st, ok := info.Sys().(*syscall.Stat_t)
		if !info.Mode().IsRegular() || !ok || st.Nlink != 1 || info.Size() == 0 {
			_ = f.Close()
			return nil, errors.New("staging file must be nonempty, regular and unlinked")
		}
	}

	return f, nil
}

func verifyStagedFile(ctx context.Context, dir int, name, digest string) error {
	want, err := hex.DecodeString(digest)
	if err != nil || len(want) != sha256.Size || hex.EncodeToString(want) != digest {
		return errors.New("invalid sha256")
	}

	f, err := openStaged(dir, name, false)
	if err != nil {
		return err
	}

	defer func() { _ = f.Close() }()

	before, err := f.Stat()
	if err != nil {
		return err
	}

	return hashStagedFile(ctx, want, f, before)
}

func hashStagedFile(ctx context.Context, want []byte, f *os.File, before os.FileInfo) error {
	h := sha256.New()
	buf := make([]byte, 128*1024)

	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		n, e := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
		}

		if e == io.EOF {
			break
		}

		if e != nil {
			return e
		}
	}

	after, err := f.Stat()
	if err != nil {
		return err
	}

	if before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return errors.New("staging file changed while read")
	}

	if !equal(h.Sum(nil), want) {
		return errors.New("staging digest mismatch")
	}

	return nil
}

func rejectDuplicateJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()

	if err := scanJSONValue(dec, 0); err != nil {
		return err
	}

	if _, err := dec.Token(); err != io.EOF {
		return errors.New("invalid trailing manifest data")
	}

	return nil
}

func scanJSONValue(dec *json.Decoder, depth int) error {
	if depth > 128 {
		return errors.New("manifest nesting too deep")
	}

	tok, err := dec.Token()
	if err != nil {
		return err
	}

	d, ok := tok.(json.Delim)
	if !ok {
		return nil
	}

	switch d {
	case '{':
		return scanJSONObject(dec, depth)
	case '[':
		return scanJSONArray(dec, depth)
	default:
		return errors.New("invalid JSON delimiter")
	}
}

func scanJSONObject(dec *json.Decoder, depth int) error {
	seen := map[string]bool{}

	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}

		name, ok := key.(string)
		if !ok || seen[name] {
			return errors.New("duplicate or invalid JSON key")
		}

		seen[name] = true

		if err := scanJSONValue(dec, depth+1); err != nil {
			return err
		}
	}

	end, err := dec.Token()
	if err != nil || end != json.Delim('}') {
		return errors.New("invalid JSON object")
	}

	return nil
}

func scanJSONArray(dec *json.Decoder, depth int) error {
	for dec.More() {
		if err := scanJSONValue(dec, depth+1); err != nil {
			return err
		}
	}

	end, err := dec.Token()
	if err != nil || end != json.Delim(']') {
		return errors.New("invalid JSON array")
	}

	return nil
}

func canonicalManifestKeys(data []byte) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil || len(top) != 2 || top["images"] == nil || top["firmware"] == nil {
		return errors.New("manifest requires canonical images and firmware fields")
	}

	return canonicalImageKeys(top)
}

func canonicalImageKeys(top map[string]json.RawMessage) error {
	var images map[string]json.RawMessage
	if err := json.Unmarshal(top["images"], &images); err != nil || len(images) == 0 {
		return errors.New("invalid images object")
	}

	check := func(raw json.RawMessage) error {
		var entry map[string]json.RawMessage
		if err := json.Unmarshal(raw, &entry); err != nil || len(entry) != 2 || entry["path"] == nil ||
			entry["sha256"] == nil {
			return errors.New("invalid entry fields")
		}

		return nil
	}
	if err := check(top["firmware"]); err != nil {
		return err
	}

	for _, raw := range images {
		if err := check(raw); err != nil {
			return err
		}
	}

	return nil
}
