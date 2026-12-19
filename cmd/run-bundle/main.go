package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// Keep only known non-secret settings; all other values are redacted.
func redacted(env []string) map[string]string {
	allowed := map[string]bool{
		"LANG":       true,
		"LC_ALL":     true,
		"LC_CTYPE":   true,
		"TERM":       true,
		"TZ":         true,
		"OFFLINE":    true,
		"CI":         true,
		"GOMAXPROCS": true,
	}
	out := map[string]string{}

	for _, line := range env {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}

		if !allowed[key] {
			value = "<redacted>"
		}

		out[key] = value
	}

	return out
}

type tail struct{ data []byte }

func (t *tail) Write(b []byte) (int, error) {
	n := len(b)
	if len(b) >= 20000 {
		t.data = append(t.data[:0], b[len(b)-20000:]...)
		return n, nil
	}

	t.data = append(t.data, b...)
	if len(t.data) > 20000 {
		t.data = append([]byte(nil), t.data[len(t.data)-20000:]...)
	}

	return n, nil
}

func writeJSON(root *os.Root, path string, v any) error {
	b, e := json.MarshalIndent(v, "", "  ")
	if e != nil {
		return e
	}

	return root.WriteFile(path, append(b, '\n'), 0o600)
}

func run(root, id, lock string, probe bool) error {
	canonical, digest, e := loadRunLock(lock)
	if e != nil {
		return e
	}

	id, e = resolveRunID(id)
	if e != nil {
		return e
	}

	dir := filepath.Join(root, id)

	base, bundle, e := openRunBundle(root, id)
	if e != nil {
		return e
	}

	defer func() { _ = base.Close() }()
	defer func() { _ = bundle.Close() }()

	if e := writeBundle(bundle, canonical, id, lock, digest, probe); e != nil {
		return e
	}

	_, e = fmt.Println(dir)

	return e
}

func loadRunLock(lock string) (canonicalData []byte, digestValue string, resultErr error) {
	raw, e := os.ReadFile(lock)
	if e != nil {
		return nil, "", e
	}

	if e := lockfile.Validate(raw); e != nil {
		return nil, "", e
	}

	canonical, e := lockfile.Canonical(raw)
	if e != nil {
		return nil, "", e
	}

	digest, e := lockfile.Digest(raw)
	if e != nil {
		return nil, "", e
	}

	return canonical, digest, nil
}

func resolveRunID(id string) (string, error) {
	if id == "" {
		var random [6]byte
		if _, e := rand.Read(random[:]); e != nil {
			return "", e
		}

		id = time.Now().UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(random[:])
	}

	if !validRunID(id) {
		return "", fmt.Errorf("invalid run id")
	}

	return id, nil
}

func validRunID(id string) bool {
	return id != "." && id != ".." && filepath.Base(id) == id && !strings.ContainsAny(id, "/\\\x00")
}

func openRunBundle(root, id string) (resultBase, resultBundle *os.Root, resultErr error) {
	if e := os.MkdirAll(root, 0o700); e != nil {
		return nil, nil, e
	}

	base, e := os.OpenRoot(root)
	if e != nil {
		return nil, nil, e
	}

	if e := base.Mkdir(id, 0o700); e != nil {
		_ = base.Close()
		return nil, nil, e
	}

	bundle, e := base.OpenRoot(id)
	if e != nil {
		_ = base.Close()
		return nil, nil, e
	}

	return base, bundle, nil
}

func writeBundle(
	bundle *os.Root,
	canonical []byte,
	id, lock, digest string,
	probe bool,
) error {
	if e := bundle.WriteFile("lock.yaml", canonical, 0o600); e != nil {
		return e
	}

	if e := writeJSON(bundle, "environment.json", redacted(os.Environ())); e != nil {
		return e
	}

	record := newRunRecord(id, digest)

	if probe {
		command, code, e := probeLock(lock)
		if e != nil {
			return e
		}

		record["commands"] = []any{command}

		state := "PASS"
		if code != 0 {
			state = "FAIL"
		}

		record["probes"] = []any{map[string]any{"name": "lock", "status": state}}
	}

	record["status"] = "complete"
	record["finished_at"] = now()

	return writeJSON(bundle, "run.json", record)
}

func newRunRecord(id, digest string) map[string]any {
	return map[string]any{
		"schema_version": 1,
		"run_id":         id,
		"lock_sha256":    digest,
		"offline":        os.Getenv("OFFLINE") == "1",
		"started_at":     now(),
		"commands":       []any{},
		"probes":         []any{},
		"status":         "created",
	}
}

func probeLock(lock string) (resultRecord map[string]any, returnCode int, resultErr error) {
	argv := []string{"go", "run", "./cmd/lock", "--lock", lock}
	// #nosec G204 -- The probe is fixed to go run cmd/lock; lock is a caller-selected argument.
	cmd := exec.Command(argv[0], argv[1:]...)

	var stdout, stderr tail

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0

	if err != nil {
		if ex, ok := errors.AsType[*exec.ExitError](err); ok {
			code = ex.ExitCode()
		} else {
			return nil, 0, err
		}
	}

	return map[string]any{
		"argv":       argv,
		"returncode": code,
		"stdout":     string(stdout.data),
		"stderr":     string(stderr.data),
		"timestamp":  now(),
	}, code, nil
}

func main() {
	root := flag.String("root", "build/runs", "output root")
	id := flag.String("run-id", "", "run identifier")
	lock := flag.String("lock", "versions.lock.yaml", "lock file")
	probe := flag.Bool("probe", false, "run versions check")

	flag.Parse()

	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}

	if err := run(*root, *id, *lock, *probe); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
