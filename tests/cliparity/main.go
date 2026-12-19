// Command cliparity supports the offline CLI regression script using Go only.
package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

type golden struct {
	Argv   []string `json:"argv"`
	Status int      `json:"status"`
	Stdout string   `json:"stdout"`
	Stderr string   `json:"stderr"`
}

func check(args []string) error {
	if len(args) < 4 {
		return errors.New("check requires fixture, case, work, status")
	}

	expected, index, status, err := loadExpectedGolden(args)
	if err != nil {
		return err
	}

	got, err := loadActualGolden(args, status)
	if err != nil {
		return err
	}

	if !reflect.DeepEqual(got, expected) {
		return fmt.Errorf("case %d mismatch\nexpected: %+v\nactual: %+v", index, expected, got)
	}

	return nil
}

func loadExpectedGolden(args []string) (expected golden, index, status int, err error) {
	// #nosec G703 -- The fixture path is selected directly by the caller.
	content, err := os.ReadFile(args[0])
	if err != nil {
		return golden{}, 0, 0, err
	}

	lines := strings.Split(strings.TrimSpace(string(content)), "\n")
	if len(lines) != fixtureCaseCount {
		return golden{}, 0, 0, fmt.Errorf("fixture must contain exactly %d cases", fixtureCaseCount)
	}

	index, err = strconv.Atoi(args[1])
	if err != nil || index < 1 || index > len(lines) {
		return golden{}, 0, 0, errors.New("invalid case number")
	}

	status, err = strconv.Atoi(args[3])
	if err != nil {
		return golden{}, 0, 0, err
	}

	if err := json.Unmarshal([]byte(lines[index-1]), &expected); err != nil {
		return golden{}, 0, 0, err
	}

	return expected, index, status, nil
}

func loadActualGolden(args []string, status int) (golden, error) {
	work, err := os.OpenRoot(args[2])
	if err != nil {
		return golden{}, err
	}
	defer func() { _ = work.Close() }()

	read := func(name string) (string, error) {
		b, e := work.ReadFile(name)
		return strings.ReplaceAll(string(b), args[2], "<WORK>"), e
	}

	out, err := read("go.norm.out")
	if err != nil {
		return golden{}, err
	}

	stderr, err := read("go.norm.err")
	if err != nil {
		return golden{}, err
	}

	argv := make([]string, 0, len(args)-4)
	for _, v := range args[4:] {
		argv = append(argv, strings.ReplaceAll(v, args[2], "<WORK>"))
	}

	return golden{argv, status, out, stderr}, nil
}

func image(args []string) error {
	if len(args) != 3 {
		return errors.New("image requires kind, file and cwd")
	}
	// #nosec G703 -- The caller selects the exact image listing to inspect.
	b, err := os.ReadFile(args[1])
	if err != nil {
		return err
	}

	var got any
	if err := json.Unmarshal(b, &got); err != nil {
		return err
	}

	var want any

	switch args[0] {
	case "list":
		want = map[string]any{"directory": filepath.Join(args[2], "build"), "images": []any{}}
	case commandStatus:
		want = map[string]any{
			"base_image": map[string]any{
				"path":       filepath.Join(args[2], "build", "k8labs-base.qcow2"),
				"present":    false,
				"size_bytes": nil,
			},
			"firmware": map[string]any{
				"path":       filepath.Join(args[2], "build", "CLOUDHV.fd"),
				"present":    false,
				"size_bytes": nil,
			},
			"bake_image": "localhost/k8labs-bake:dev",
		}
	default:
		return errors.New("unknown image check")
	}

	if !reflect.DeepEqual(got, want) {
		return fmt.Errorf("image JSON mismatch: %#v", got)
	}

	return nil
}

func negative(args []string) error {
	if len(args) != 1 {
		return errors.New("negative requires destination")
	}

	config, err := os.ReadFile("k8labs.yaml")
	if err != nil {
		return err
	}

	manifest, err := os.ReadFile("capi/cluster.yaml")
	if err != nil {
		return err
	}

	lock, err := os.ReadFile("versions.lock.yaml")
	if err != nil {
		return err
	}

	directory, err := filepath.Abs(args[0])
	if err != nil {
		return err
	}

	if err := writeNegativeFixtures(directory, config, manifest); err != nil {
		return err
	}

	return writeNegativeLockFixtures(directory, config, lock)
}

func writeNegativeFixtures(directory string, config, manifest []byte) error {
	c, m := string(config), string(manifest)
	replace := func(source, old, new string) (string, error) {
		if !strings.Contains(source, old) {
			return "", fmt.Errorf("fixture field missing: %s", old)
		}

		return strings.Replace(source, old, new, 1), nil
	}

	dest, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}

	defer func() { _ = dest.Close() }()

	write := func(name, data string) error {
		return dest.WriteFile(name+".yaml", []byte(data), 0o600)
	}
	for _, tc := range []struct{ name, source, old, new string }{
		{"schema", c, "schema_version: 1", "schema_version: 99"},
		{"default", c, "default_cluster: k8labs", "default_cluster: missing"},
		{"bridge", c, "bridge_name: k8sbr0", `bridge_name: ""`},
		{"cidr", c, "cidr: 192.168.124.0/24", "cidr: 10.0.0.0/33"},
		{"gateway", c, "gateway: 192.168.124.1", "gateway: 10.0.0.1"},
		{"dns", c, "dns: 192.168.124.1", "dns: 10.0.0.1"},
		{"label", m, "cluster.x-k8s.io/cluster-name: k8labs", "cluster.x-k8s.io/cluster-name: wrong"},
		{"class", m, "class: default-worker\n          replicas:", "class: no-such\n          replicas:"},
		{"negative-replicas", m, "replicas: 1", "replicas: -1"},
		{"zero-machine", m, "cpu: 2", "cpu: 0"},
		{"wrong-version", m, "version: v1.37.0", "version: v1.36.0"},
		{"empty-selector", m, "cluster.x-k8s.io/cluster-name: k8labs", `cluster.x-k8s.io/cluster-name: ""`},
		{"wrong-image", m, "/host-state/images/k8labs-base.qcow2", "/host-state/images/wrong.qcow2"},
		{"default-missing", c, "default_cluster: k8labs\n", ""},
		{"default-empty", c, "default_cluster: k8labs", `default_cluster: ""`},
		{"retention-zero", c, "snapshots:\n  retention:\n    keep: 3", "snapshots:\n  retention:\n    keep: 0"},
		{"replicas-zero", c, "        class: default-worker\n        replicas: 1", "        class: default-worker\n        replicas: 0"},
		{"cp-cpu-zero", c, "    control_plane:\n      cpu: 2", "    control_plane:\n      cpu: 0"},
		{"timeout-zero", c, "  timeouts:\n    default: 600", "  timeouts:\n    default: 0"},
		{"namespace-empty", c, "    namespace: default", `    namespace: ""`},
		{"manifest-missing", c, "    manifest: capi/cluster.yaml", "    manifest: capi/none.yaml"},
	} {
		v, e := replace(tc.source, tc.old, tc.new)
		if e != nil {
			return e
		}

		if e := write(tc.name, v); e != nil {
			return e
		}
	}

	multiple, err := replace(c, "schema_version: 1", "schema_version: 2")
	if err != nil {
		return err
	}

	multiple, err = replace(multiple, "default: 600", "default: 0")
	if err != nil {
		return err
	}

	for name, value := range map[string]string{"unknown": c + "\nunknown_option: true\n", "yaml": "clusters: [\n", "empty": "", "multiple": multiple} {
		if err := write(name, value); err != nil {
			return err
		}
	}

	return nil
}

func writeNegativeLockFixtures(directory string, config, lock []byte) error {
	c, l := string(config), string(lock)
	replace := func(source, old, new string) (string, error) {
		if !strings.Contains(source, old) {
			return "", fmt.Errorf("fixture lock field missing: %s", old)
		}

		return strings.Replace(source, old, new, 1), nil
	}

	dest, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}

	defer func() { _ = dest.Close() }()

	lockConfig, err := replace(c, "lock_file: versions.lock.yaml", "lock_file: <LOCK>")
	if err != nil {
		return err
	}

	for _, tc := range []struct{ name, old, new string }{
		{"schema-v1", "schema_version: 2", "schema_version: 1"},
		{
			"artifact-bad-sha",
			"    cache_path: \"provider/cluster-api-hypervisor-v0.3.17.tar.gz\"\n    sha256: \"160687cc486f37429e7f2e4aa06576fe94f819a5e8446d1735e0c6edb12091b4\"",
			"    cache_path: \"provider/cluster-api-hypervisor-v0.3.17.tar.gz\"\n    sha256: \"abc\"",
		},
		{
			"artifact-http",
			"    cache_path: \"provider/cluster-api-hypervisor-v0.3.17.tar.gz\"\n    sha256: \"160687cc486f37429e7f2e4aa06576fe94f819a5e8446d1735e0c6edb12091b4\"\n    url: \"https://codeload.github.com/moeryomenko/cluster-api-hypervisor/tar.gz/refs/tags/v0.3.17\"",
			"    cache_path: \"provider/cluster-api-hypervisor-v0.3.17.tar.gz\"\n    sha256: \"160687cc486f37429e7f2e4aa06576fe94f819a5e8446d1735e0c6edb12091b4\"\n    url: \"http://codeload.github.com/moeryomenko/cluster-api-hypervisor/tar.gz/refs/tags/v0.3.17\"",
		},
		{
			"artifact-dup-path",
			"  - id: \"cert-manager-v1.21.2-manifest\"\n    cache_path: \"manifests/cert-manager-v1.21.2.yaml\"",
			"  - id: \"cert-manager-v1.21.2-manifest\"\n    cache_path: \"provider/cluster-api-hypervisor-v0.3.17.tar.gz\"",
		},
		{
			"artifact-unsafe-path",
			"    cache_path: \"provider/cluster-api-hypervisor-v0.3.17.tar.gz\"",
			"    cache_path: \"../escape\"",
		},
		{
			"oci-bad-ref",
			"    reference: \"kindest/node:v1.37.0@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6\"",
			"    reference: \"kindest/node:v1.37.0\"",
		},
		{
			"oci-bad-platform",
			"    reference: \"kindest/node:v1.37.0@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6\"\n    platform: \"linux/amd64\"",
			"    reference: \"kindest/node:v1.37.0@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6\"\n    platform: \"linux\"",
		},
	} {
		mutatedLock, e := replace(l, tc.old, tc.new)
		if e != nil {
			return e
		}

		lockPath := filepath.Join(directory, "lock-"+tc.name+".yaml")
		if e := dest.WriteFile("lock-"+tc.name+".yaml", []byte(mutatedLock), 0o600); e != nil {
			return e
		}

		text := strings.Replace(lockConfig, "<LOCK>", lockPath, 1)
		if e := dest.WriteFile("lock-"+tc.name+"-config.yaml", []byte(text), 0o600); e != nil {
			return e
		}
	}

	return nil
}

func fixture(args []string) error {
	if len(args) != 1 {
		return errors.New("fixture requires home")
	}

	id := "2026-10-15T12-00-00Z"

	baseRoot, err := os.OpenRoot(args[0])
	if err != nil {
		return err
	}

	defer func() { _ = baseRoot.Close() }()

	root := filepath.Join(".local", "state", "k8labs", "snapshots", "k8labs")

	snap := filepath.Join(root, "snapshots", id)
	if err := baseRoot.MkdirAll(snap, 0o700); err != nil {
		return err
	}

	journal := `{"schema_version": 1, "snapshot": "2026-10-15T12-00-00Z", "cluster": "k8labs", "pid": 1, "started_at": 123, "updated_at": 124, "phase": "complete", "last_completed": "completed", "current": "completed", "steps": {"completed": 124}, "error": null}`

	type record struct {
		Name string `json:"name"`
		Size int    `json:"size"`
		SHA  string `json:"sha256"`
	}

	var records []record

	for _, f := range []struct{ name, data string }{{etcdDbFile, "example"}, {kindYAMLFile, "kind: Cluster"}, {snapshotCAPIFile, "{}"}, {snapshotJournalFile, journal}} {
		b := []byte(f.data)
		if err := baseRoot.WriteFile(filepath.Join(snap, f.name), b, 0o600); err != nil {
			return err
		}

		sum := sha256.Sum256(b)
		records = append(records, record{f.name, len(b), hex.EncodeToString(sum[:])})
	}

	sum := sha256.Sum256([]byte("kind: Cluster"))
	metadata := map[string]any{
		keySchemaVersion: 2,
		"id":             id,
		keyCluster:       "k8labs",
		"kind_cluster":   kindLabel,
		"created_at":     123,
		"status":         "complete",
		"tool_version":   "test",
		keyPaths: map[string]string{
			etcdLabel:     etcdDbFile,
			"kind_config": kindYAMLFile,
			keyCAPIState:  snapshotCAPIFile,
			"journal":     snapshotJournalFile,
		},
		etcdLabel: map[string]any{
			keyFile:          etcdDbFile,
			"member":         "m",
			"peer_url":       "p",
			"endpoint":       "e",
			"revision":       1,
			"keys":           1,
			keySize:          7,
			"server_version": "v",
		},
		kindLabel: map[string]any{
			"name":          kindLabel,
			"node":          nodeLabel,
			"config_file":   kindYAMLFile,
			"config_sha256": hex.EncodeToString(sum[:]),
		},
		"restore_path": etcdLabel,
		"files":        records,
	}

	b, err := json.Marshal(metadata)
	if err != nil {
		return err
	}

	if err := baseRoot.WriteFile(filepath.Join(snap, "metadata.json"), b, 0o600); err != nil {
		return err
	}

	return baseRoot.Symlink(filepath.Join("snapshots", id), filepath.Join(root, "current"))
}

func hexDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func writeFixtureFile(root *os.Root, relative string, data []byte) error {
	parent := filepath.Dir(relative)
	if parent != "." {
		if err := root.MkdirAll(parent, 0o700); err != nil {
			return err
		}
	}

	return root.WriteFile(relative, data, 0o600)
}

func writeFixtureSymlink(root *os.Root, link, target string) error {
	parent := filepath.Dir(link)
	if parent != "." {
		if err := root.MkdirAll(parent, 0o700); err != nil {
			return err
		}
	}

	if _, err := root.Lstat(link); err == nil {
		if err := root.Remove(link); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	return root.Symlink(target, link)
}

func writeFixtureConfig(root *os.Root, relative string, changes ...[2]string) error {
	content, err := os.ReadFile("k8labs.yaml")
	if err != nil {
		return err
	}

	text := string(content)
	for _, change := range changes {
		if !strings.Contains(text, change[0]) {
			return fmt.Errorf("fixture config field missing: %s", change[0])
		}

		text = strings.Replace(text, change[0], change[1], 1)
	}

	return writeFixtureFile(root, relative, []byte(text))
}

type cacheFixtureData struct {
	lock            []byte
	canonical       []byte
	digest          string
	artifact        []byte
	artifactSHA     string
	configBlob      []byte
	configHex       string
	layer           []byte
	layerHex        string
	manifest        []byte
	manifestHex     string
	artifactsJSON   []byte
	ociImagesJSON   []byte
	checksums       []byte
	completeJSON    []byte
	badCompleteJSON []byte
}

func buildCacheFixtureData() (cacheFixtureData, error) {
	data := cacheFixtureData{
		artifact:   []byte("artifact-body"),
		configBlob: []byte(`{"os":"linux","architecture":"amd64"}`),
		layer:      []byte("layer-body"),
	}
	data.artifactSHA = hexDigest(data.artifact)
	data.configHex = hexDigest(data.configBlob)
	data.layerHex = hexDigest(data.layer)
	data.manifest = []byte(fmt.Sprintf(
		`{"schemaVersion":2,"config":{"digest":"sha256:%s","size":%d},"layers":[{"digest":"sha256:%s","size":%d}]}`,
		data.configHex,
		len(data.configBlob),
		data.layerHex,
		len(data.layer),
	))
	data.manifestHex = hexDigest(data.manifest)
	data.lock = []byte(fmt.Sprintf(cacheLockTemplate, data.manifestHex, data.artifactSHA))

	canonical, err := lockfile.Canonical(data.lock)
	if err != nil {
		return cacheFixtureData{}, err
	}

	data.canonical = canonical
	data.digest = hexDigest(canonical)

	data.artifactsJSON, err = jsonLine([]map[string]string{{
		"id":         "fixture-artifact",
		"cache_path": "manifests/fixture.bin",
		keySHA256:    data.artifactSHA,
		"url":        "https://example.invalid/fixture.bin",
	}})
	if err != nil {
		return cacheFixtureData{}, err
	}

	data.ociImagesJSON, err = jsonLine([]map[string]string{{
		"id":              "kind-node",
		"cache_path":      "oci/kind-node",
		"reference":       "kindest/node@sha256:" + data.manifestHex,
		"manifest_digest": "sha256:" + data.manifestHex,
		"platform":        "linux/amd64",
	}})
	if err != nil {
		return cacheFixtureData{}, err
	}

	data.checksums = []byte(fmt.Sprintf("%s  manifests/fixture.bin\n", data.artifactSHA))
	data.completeJSON = []byte(fmt.Sprintf(
		"{\"schema_version\":1,\"lock_sha256\":%q,\"artifact_count\":1,\"oci_image_count\":1}\n",
		data.digest,
	))
	data.badCompleteJSON = []byte(
		"{\"schema_version\":1,\"lock_sha256\":\"bad\",\"artifact_count\":1,\"oci_image_count\":1}\n",
	)

	return data, nil
}

func jsonLine(value any) ([]byte, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}

	return append(encoded, '\n'), nil
}

func cacheFixture(args []string) error {
	if len(args) != 1 {
		return errors.New("cache-fixture requires work")
	}

	root, err := os.OpenRoot(args[0])
	if err != nil {
		return err
	}

	defer func() { _ = root.Close() }()

	data, err := buildCacheFixtureData()
	if err != nil {
		return err
	}

	if err := writeFixtureFile(root, filepath.Join("cache", "lock.yaml"), data.lock); err != nil {
		return err
	}

	for _, variant := range []string{
		"valid",
		"missing-artifact",
		"corrupt-artifact",
		variantMissingMetadata,
		"mismatch-inventory",
		"bad-oci",
		"bad-complete",
		"lock-missing",
		"checksums-bad",
		"artifacts-extra-field",
		"oci-metadata-wrong-ref",
		"complete-artifact-count",
		"layout-wrong-version",
		"index-missing",
		"index-two-manifests",
		"index-wrong-digest",
		"manifest-blob-missing",
		"manifest-blob-corrupt",
		"layer-missing",
		"layer-corrupt",
	} {
		if err := writeCacheGeneration(root, variant, data); err != nil {
			return err
		}

		lockPath := filepath.Join(args[0], "cache", "lock.yaml")

		cacheRoot := filepath.Join(args[0], "cache", "roots", variant)
		if err := writeFixtureConfig(
			root,
			filepath.Join("cache", variant+".yaml"),
			[2]string{"lock_file: versions.lock.yaml", "lock_file: " + lockPath},
			[2]string{"cache_root: ~/.cache/k8labs", "cache_root: " + cacheRoot},
		); err != nil {
			return err
		}
	}

	return writeFixtureConfig(
		root,
		filepath.Join("cache", "missing-lock.yaml"),
		[2]string{
			"lock_file: versions.lock.yaml",
			"lock_file: " + filepath.Join(args[0], "cache", "missing.yaml"),
		},
	)
}

func writeCacheGeneration(root *os.Root, variant string, data cacheFixtureData) error {
	base := filepath.Join("cache", "roots", variant, "locks", data.digest)
	if err := writeCacheFixedFiles(root, base, data); err != nil {
		return err
	}

	if err := writeCacheArtifactFile(root, base, variant, data); err != nil {
		return err
	}

	if err := writeCacheMetadataFiles(root, base, variant, data); err != nil {
		return err
	}

	if err := writeCacheConfigBlob(root, base, variant, data); err != nil {
		return err
	}

	return mutateCacheGeneration(root, base, variant, data)
}

func mutateCacheGeneration(root *os.Root, base, variant string, data cacheFixtureData) error {
	zeroDigest := strings.Repeat("0", 64)
	ociDir := filepath.Join(base, "oci", "kind-node")
	blobs := filepath.Join(ociDir, "blobs", keySHA256)

	mutations := map[string]func() error{
		"lock-missing": func() error { return root.Remove(filepath.Join(base, "lock.json")) },
		"checksums-bad": func() error {
			return writeFixtureFile(root, filepath.Join(base, "checksums.txt"), []byte("deadbeef  manifests/fixture.bin\n"))
		},
		"artifacts-extra-field": func() error {
			text := strings.Replace(
				string(data.artifactsJSON),
				`"url":"https://example.invalid/fixture.bin"`,
				`"url":"https://example.invalid/fixture.bin","extra":"x"`,
				1,
			)

			return writeFixtureFile(root, filepath.Join(base, "artifacts.json"), []byte(text))
		},
		"oci-metadata-wrong-ref": func() error {
			text := strings.ReplaceAll(string(data.ociImagesJSON), data.manifestHex, zeroDigest)

			return writeFixtureFile(root, filepath.Join(base, "oci-images.json"), []byte(text))
		},
		"complete-artifact-count": func() error {
			text := strings.Replace(string(data.completeJSON), `"artifact_count":1`, `"artifact_count":2`, 1)

			return writeFixtureFile(root, filepath.Join(base, "complete.json"), []byte(text))
		},
		"layout-wrong-version": func() error {
			return writeFixtureFile(root, filepath.Join(ociDir, "oci-layout"), []byte(`{"imageLayoutVersion":"2.0.0"}`))
		},
		"index-missing": func() error { return root.Remove(filepath.Join(ociDir, "index.json")) },
		"index-two-manifests": func() error {
			return writeFixtureFile(
				root,
				filepath.Join(ociDir, "index.json"),
				[]byte(
					fmt.Sprintf(
						`{"schemaVersion":2,"manifests":[{"digest":"sha256:%s"},{"digest":"sha256:%s"}]}`,
						zeroDigest,
						strings.Repeat("1", 64),
					),
				),
			)
		},
		"index-wrong-digest": func() error {
			return writeFixtureFile(
				root,
				filepath.Join(ociDir, "index.json"),
				[]byte(fmt.Sprintf(`{"schemaVersion":2,"manifests":[{"digest":"sha256:%s"}]}`, zeroDigest)),
			)
		},
		"manifest-blob-missing": func() error {
			return root.Remove(filepath.Join(blobs, data.manifestHex))
		},
		"manifest-blob-corrupt": func() error {
			return writeFixtureFile(root, filepath.Join(blobs, data.manifestHex), []byte("tampered"))
		},
		"layer-missing": func() error { return root.Remove(filepath.Join(blobs, data.layerHex)) },
		"layer-corrupt": func() error {
			return writeFixtureFile(root, filepath.Join(blobs, data.layerHex), []byte("tampered"))
		},
	}

	if mutate := mutations[variant]; mutate != nil {
		return mutate()
	}

	return nil
}

func writeCacheFixedFiles(root *os.Root, base string, data cacheFixtureData) error {
	fixed := []struct {
		name string
		data []byte
	}{
		{"lock.json", data.canonical},
		{"oci-images.json", data.ociImagesJSON},
		{"checksums.txt", data.checksums},
		{"oci/kind-node/oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`)},
		{
			"oci/kind-node/index.json",
			[]byte(fmt.Sprintf(`{"schemaVersion":2,"manifests":[{"digest":"sha256:%s"}]}`, data.manifestHex)),
		},
		{"oci/kind-node/blobs/sha256/" + data.manifestHex, data.manifest},
		{"oci/kind-node/blobs/sha256/" + data.layerHex, data.layer},
	}
	for _, file := range fixed {
		if err := writeFixtureFile(root, filepath.Join(base, file.name), file.data); err != nil {
			return err
		}
	}

	return nil
}

func writeCacheArtifactFile(root *os.Root, base, variant string, data cacheFixtureData) error {
	if variant == "missing-artifact" {
		return nil
	}

	artifact := data.artifact
	if variant == "corrupt-artifact" {
		artifact = []byte("tampered")
	}

	return writeFixtureFile(root, filepath.Join(base, "manifests", "fixture.bin"), artifact)
}

func writeCacheMetadataFiles(root *os.Root, base, variant string, data cacheFixtureData) error {
	artifacts := data.artifactsJSON
	if variant == "mismatch-inventory" {
		artifacts = []byte("[]\n")
	}

	if err := writeFixtureFile(root, filepath.Join(base, "artifacts.json"), artifacts); err != nil {
		return err
	}

	if variant == variantMissingMetadata {
		return nil
	}

	complete := data.completeJSON
	if variant == "bad-complete" {
		complete = data.badCompleteJSON
	}

	return writeFixtureFile(root, filepath.Join(base, "complete.json"), complete)
}

func writeCacheConfigBlob(root *os.Root, base, variant string, data cacheFixtureData) error {
	if variant == "bad-oci" {
		return nil
	}

	blob := filepath.Join(base, "oci", "kind-node", "blobs", keySHA256, data.configHex)

	return writeFixtureFile(root, blob, data.configBlob)
}

type snapshotRecord struct {
	Name string `json:"name"`
	Size int    `json:"size"`
	SHA  string `json:"sha256"`
}

type snapshotOverlay struct {
	name    string
	content []byte
}
type snapshotExtraFile struct {
	name string
	data []byte
}
type snapshotSpec struct {
	id              string
	cluster         string
	unix            uint64
	phase           string
	status          string
	order           []string
	files           map[string][]byte
	diskOverride    map[string][]byte
	omitFiles       map[string]bool
	omitRecords     map[string]bool
	omitMetadata    bool
	overlayBacking  string
	overlays        []snapshotOverlay
	extraFiles      []snapshotExtraFile
	metadataMutator func(map[string]any)
	emptyDir        bool
	currentTarget   string
}

func newSnapshotSpec(id, cluster, phase, status string, unix uint64) *snapshotSpec {
	fixture := &snapshotSpec{
		id:            id,
		cluster:       cluster,
		unix:          unix,
		phase:         phase,
		status:        status,
		order:         []string{etcdDbFile, kindYAMLFile, snapshotCAPIFile, snapshotJournalFile},
		files:         map[string][]byte{},
		diskOverride:  map[string][]byte{},
		omitFiles:     map[string]bool{},
		omitRecords:   map[string]bool{},
		currentTarget: "snapshots/" + id,
	}
	fixture.files[etcdDbFile] = []byte("example")
	fixture.files[kindYAMLFile] = []byte("kind: Cluster")
	fixture.files[snapshotCAPIFile] = []byte("{}")
	fixture.files[snapshotJournalFile] = snapshotJournalBytes(id, cluster, phase, unix)

	return fixture
}

func newNamedSnapshot(modify func(*snapshotSpec)) *snapshotSpec {
	fixture := newSnapshotSpec(
		snapshotFixtureIDOne,
		snapshotFixtureCluster,
		"complete",
		"complete",
		snapshotFixtureUnixOne,
	)
	if modify != nil {
		modify(fixture)
	}

	return fixture
}

func snapshotJournalBytes(id, cluster, phase string, unix uint64) []byte {
	return []byte(fmt.Sprintf(
		`{"schema_version":1,"snapshot":%q,"cluster":%q,"pid":1,"started_at":%d,"updated_at":%d,"phase":%q,"last_completed":"completed","current":"completed","steps":{"completed":%d},"error":null}`,
		id,
		cluster,
		unix,
		unix+1,
		phase,
		unix+1,
	))
}

func snapshotJournalBytesWith(
	id, cluster, phase string,
	unix uint64,
	changes map[string]any,
) []byte {
	document := map[string]any{
		keySchemaVersion: 1,
		"snapshot":       id,
		keyCluster:       cluster,
		"pid":            1,
		"started_at":     unix,
		"updated_at":     unix + 1,
		"phase":          phase,
		keyLastCompleted: keyCompleted,
		"current":        keyCompleted,
		"steps":          map[string]any{keyCompleted: unix + 1},
		"error":          nil,
	}
	for key, value := range changes {
		document[key] = value
	}

	encoded, _ := json.Marshal(document)

	return encoded
}

func addSnapshotFile(fixture *snapshotSpec, name string, content []byte) {
	fixture.files[name] = content
	fixture.order = append(fixture.order, name)
}

func (fixture *snapshotSpec) write(root *os.Root, storeBase string) error {
	snapRel := filepath.Join(storeBase, "store", fixture.cluster, "snapshots", fixture.id)
	if fixture.emptyDir {
		return root.MkdirAll(snapRel, 0o700)
	}

	if err := writeSnapshotFiles(root, fixture, snapRel); err != nil {
		return err
	}

	if err := writeSnapshotMetadata(root, fixture, snapRel); err != nil {
		return err
	}

	if err := writeSnapshotOverlay(root, fixture, storeBase); err != nil {
		return err
	}

	return writeSnapshotCurrent(root, fixture, storeBase)
}

func snapshotRecords(fixture *snapshotSpec) []snapshotRecord {
	records := make([]snapshotRecord, 0, len(fixture.order))
	for _, name := range fixture.order {
		if fixture.omitRecords[name] {
			continue
		}

		content := fixture.files[name]
		records = append(records, snapshotRecord{name, len(content), hexDigest(content)})
	}

	return records
}

func writeSnapshotFiles(root *os.Root, fixture *snapshotSpec, snapRel string) error {
	for _, name := range fixture.order {
		if fixture.omitFiles[name] {
			continue
		}

		content := fixture.files[name]
		if override, ok := fixture.diskOverride[name]; ok {
			content = override
		}

		if err := writeFixtureFile(root, filepath.Join(snapRel, name), content); err != nil {
			return err
		}
	}

	for _, extra := range fixture.extraFiles {
		if err := writeFixtureFile(root, filepath.Join(snapRel, extra.name), extra.data); err != nil {
			return err
		}
	}

	return nil
}

func writeSnapshotMetadata(root *os.Root, fixture *snapshotSpec, snapRel string) error {
	if fixture.omitMetadata {
		return nil
	}

	metadata := map[string]any{
		keySchemaVersion: 2,
		"id":             fixture.id,
		keyCluster:       fixture.cluster,
		"kind_cluster":   kindLabel,
		"created_at":     fixture.unix,
		"status":         fixture.status,
		"tool_version":   "test",
		keyPaths: map[string]string{
			"etcd":        etcdDbFile,
			"kind_config": kindYAMLFile,
			keyCAPIState:  snapshotCAPIFile,
			"journal":     snapshotJournalFile,
		},
		"etcd": map[string]any{
			keyFile: etcdDbFile, "member": "m", "peer_url": "p", "endpoint": "e",
			"revision": 1, "keys": 1, keySize: 7, "server_version": "v",
		},
		"kind": map[string]any{
			"name": kindLabel, "node": nodeLabel, "config_file": kindYAMLFile,
			"config_sha256": hexDigest(fixture.files[kindYAMLFile]),
		},
		"restore_path": etcdLabel,
		"files":        snapshotRecords(fixture),
	}
	if fixture.metadataMutator != nil {
		fixture.metadataMutator(metadata)
	}

	encoded, err := json.Marshal(metadata)
	if err != nil {
		return err
	}

	return writeFixtureFile(root, filepath.Join(snapRel, "metadata.json"), encoded)
}

func writeSnapshotOverlay(root *os.Root, fixture *snapshotSpec, storeBase string) error {
	overlayDir := filepath.Join(storeBase, "store", fixture.cluster, "overlay")
	if fixture.overlayBacking != "" {
		overlay := filepath.Join(overlayDir, "disk.qcow2")
		if err := writeFixtureFile(root, overlay, qcowOverlay(fixture.overlayBacking)); err != nil {
			return err
		}
	}

	for _, item := range fixture.overlays {
		if err := writeFixtureFile(root, filepath.Join(overlayDir, item.name), item.content); err != nil {
			return err
		}
	}

	return nil
}

func writeSnapshotCurrent(root *os.Root, fixture *snapshotSpec, storeBase string) error {
	if fixture.currentTarget == "-" {
		return nil
	}

	link := filepath.Join(storeBase, "store", fixture.cluster, "current")

	return writeFixtureSymlink(root, link, fixture.currentTarget)
}

func qcowOverlay(backing string) []byte {
	content := make([]byte, 104+len(backing))
	copy(content, "QFI\xfb")
	binary.BigEndian.PutUint32(content[4:8], 3)
	binary.BigEndian.PutUint64(content[8:16], 104)
	// #nosec G115 -- fixture backing paths are short constants.
	binary.BigEndian.PutUint32(content[16:20], uint32(len(backing)))
	copy(content[104:], backing)

	return content
}

func snapshotFixture(args []string) error {
	if len(args) != 1 {
		return errors.New("snapshot-fixture requires work")
	}

	root, err := os.OpenRoot(args[0])
	if err != nil {
		return err
	}

	defer func() { _ = root.Close() }()

	type variant struct {
		name  string
		build func() []*snapshotSpec
	}

	single := func(modify func(*snapshotSpec)) func() []*snapshotSpec {
		return func() []*snapshotSpec {
			return []*snapshotSpec{newNamedSnapshot(modify)}
		}
	}

	variants := []variant{
		{"valid", func() []*snapshotSpec {
			return []*snapshotSpec{newNamedSnapshot(nil)}
		}},
		{"damaged", func() []*snapshotSpec {
			fixture := newSnapshotSpec(
				snapshotFixtureIDOne,
				snapshotFixtureCluster,
				"complete",
				"complete",
				snapshotFixtureUnixOne,
			)
			fixture.diskOverride[etcdDbFile] = []byte("corrupt")

			return []*snapshotSpec{fixture}
		}},
		{"incomplete", func() []*snapshotSpec {
			return []*snapshotSpec{
				newSnapshotSpec(snapshotFixtureIDOne, snapshotFixtureCluster, "running", "complete", snapshotFixtureUnixOne),
			}
		}},
		{"failed-status", func() []*snapshotSpec {
			return []*snapshotSpec{
				newSnapshotSpec(snapshotFixtureIDOne, snapshotFixtureCluster, "complete", "failed", snapshotFixtureUnixOne),
			}
		}},
		{"missing-file", func() []*snapshotSpec {
			fixture := newSnapshotSpec(
				snapshotFixtureIDOne,
				snapshotFixtureCluster,
				"complete",
				"complete",
				snapshotFixtureUnixOne,
			)
			fixture.omitFiles[snapshotCAPIFile] = true

			return []*snapshotSpec{fixture}
		}},
		{variantMissingMetadata, func() []*snapshotSpec {
			fixture := newSnapshotSpec(
				snapshotFixtureIDOne,
				snapshotFixtureCluster,
				"complete",
				"complete",
				snapshotFixtureUnixOne,
			)
			fixture.omitMetadata = true

			return []*snapshotSpec{fixture}
		}},
		{"missing-journal", func() []*snapshotSpec {
			fixture := newSnapshotSpec(
				snapshotFixtureIDOne,
				snapshotFixtureCluster,
				"complete",
				"complete",
				snapshotFixtureUnixOne,
			)
			fixture.omitFiles[snapshotJournalFile] = true

			return []*snapshotSpec{fixture}
		}},
		{"unrecorded", func() []*snapshotSpec {
			fixture := newSnapshotSpec(
				snapshotFixtureIDOne,
				snapshotFixtureCluster,
				"complete",
				"complete",
				snapshotFixtureUnixOne,
			)
			fixture.omitRecords[snapshotCAPIFile] = true

			return []*snapshotSpec{fixture}
		}},
		{"multi", func() []*snapshotSpec {
			first := newSnapshotSpec(
				snapshotFixtureIDOne,
				snapshotFixtureCluster,
				"complete",
				"complete",
				snapshotFixtureUnixOne,
			)
			first.currentTarget = "-"
			second := newSnapshotSpec(
				snapshotFixtureIDTwo,
				snapshotFixtureCluster,
				"complete",
				"complete",
				snapshotFixtureUnixTwo,
			)

			return []*snapshotSpec{first, second}
		}},
		{"dangling-overlay", func() []*snapshotSpec {
			fixture := newSnapshotSpec(
				snapshotFixtureIDOne,
				snapshotFixtureCluster,
				"complete",
				"complete",
				snapshotFixtureUnixOne,
			)
			fixture.overlayBacking = "../snapshots/not-an-id/vm-node.qcow2"

			return []*snapshotSpec{fixture}
		}},
		{"dangling-current", func() []*snapshotSpec {
			fixture := newSnapshotSpec(
				snapshotFixtureIDOne,
				snapshotFixtureCluster,
				"complete",
				"complete",
				snapshotFixtureUnixOne,
			)
			fixture.currentTarget = "snapshots/" + snapshotFixtureIDTwo

			return []*snapshotSpec{fixture}
		}},
		{"overlay-pin", single(func(fixture *snapshotSpec) {
			fixture.overlays = append(fixture.overlays, snapshotOverlay{
				name:    "disk.qcow2",
				content: qcowOverlay("../snapshots/" + snapshotFixtureIDOne + "/vm-node.qcow2"),
			})
		})},
		{"overlay-metadata-pin", single(func(fixture *snapshotSpec) {
			fixture.metadataMutator = func(metadata map[string]any) {
				metadata["dependencies"] = []map[string]any{{
					keyMachine: nodeLabel,
					"overlay":  "overlay/disk.qcow2",
					"snapshot": snapshotFixtureIDOne,
				}}
			}
		})},
		{"overlay-short-qcow", single(func(fixture *snapshotSpec) {
			fixture.overlays = append(fixture.overlays, snapshotOverlay{
				name: "disk.qcow2", content: []byte("QFI\xfb"),
			})
		})},
		{"overlay-weird-name", single(func(fixture *snapshotSpec) {
			fixture.overlays = append(fixture.overlays, snapshotOverlay{
				name:    "we\"ird<&>\\name.qcow2",
				content: qcowOverlay("../snapshots/" + snapshotFixtureIDOne + "/vm-node.qcow2"),
			})
		})},
		{"orphan", single(func(fixture *snapshotSpec) {
			fixture.extraFiles = append(fixture.extraFiles, snapshotExtraFile{
				name: "orphan.bin", data: []byte("orphan"),
			})
		})},
		{"empty-dir", func() []*snapshotSpec {
			valid := newNamedSnapshot(nil)
			empty := newSnapshotSpec(
				snapshotFixtureIDTwo,
				snapshotFixtureCluster,
				"complete",
				"complete",
				snapshotFixtureUnixTwo,
			)
			empty.emptyDir = true
			empty.currentTarget = "-"

			return []*snapshotSpec{valid, empty}
		}},
		{"schema-v1", single(func(fixture *snapshotSpec) {
			fixture.metadataMutator = func(metadata map[string]any) { metadata[keySchemaVersion] = 1 }
		})},
		{"schema-v3", single(func(fixture *snapshotSpec) {
			fixture.metadataMutator = func(metadata map[string]any) { metadata[keySchemaVersion] = 3 }
		})},
		{"kind-cluster-empty", single(func(fixture *snapshotSpec) {
			fixture.metadataMutator = func(metadata map[string]any) { metadata["kind_cluster"] = "" }
		})},
		{"files-empty", single(func(fixture *snapshotSpec) {
			fixture.metadataMutator = func(metadata map[string]any) {
				metadata["files"] = []snapshotRecord{}
			}
		})},
		{"files-dup", single(func(fixture *snapshotSpec) {
			fixture.metadataMutator = func(metadata map[string]any) {
				files := metadata["files"].([]snapshotRecord)
				metadata["files"] = append(files, files[0])
			}
		})},
		{"metadata-id-special", single(func(fixture *snapshotSpec) {
			fixture.metadataMutator = func(metadata map[string]any) {
				metadata["id"] = "other\"<&>\\"
			}
		})},
		{"pki-valid", single(func(fixture *snapshotSpec) {
			content := []byte("pki-archive")
			addSnapshotFile(fixture, kindPKIArchive, content)
			fixture.metadataMutator = func(metadata map[string]any) {
				metadata[keyPaths].(map[string]string)["kind_pki"] = kindPKIArchive
				metadata["kind_pki"] = map[string]any{
					keyFile: kindPKIArchive, "node_ip": "10.0.0.2",
					keyPaths: []string{"/etc/kubernetes/pki"}, keySize: len(content),
					keySHA256: hexDigest(content), "compression": "zstd",
				}
			}
		})},
		{"pki-not-recorded", single(func(fixture *snapshotSpec) {
			content := []byte("pki-archive")
			addSnapshotFile(fixture, kindPKIArchive, content)
			fixture.omitRecords[kindPKIArchive] = true
			fixture.metadataMutator = func(metadata map[string]any) {
				metadata[keyPaths].(map[string]string)["kind_pki"] = kindPKIArchive
				metadata["kind_pki"] = map[string]any{
					keyFile: kindPKIArchive, "node_ip": "10.0.0.2",
					keyPaths: []string{}, keySize: len(content), keySHA256: hexDigest(content),
				}
			}
		})},
		{"vmdisk-valid", single(func(fixture *snapshotSpec) {
			content := []byte("disk-body")
			addSnapshotFile(fixture, "vm-node.qcow2", content)
			fixture.metadataMutator = func(metadata map[string]any) {
				metadata["vm_disks"] = []map[string]any{{
					keyMachine: nodeLabel, "source": "base.qcow2", keyFile: "vm-node.qcow2",
					"copy_mode": "reflink", keySize: len(content), keySHA256: hexDigest(content),
				}}
			}
		})},
		{"vmdisk-bad-name", single(func(fixture *snapshotSpec) {
			content := []byte("disk-body")
			addSnapshotFile(fixture, "vm-node.qcow2", content)
			fixture.metadataMutator = func(metadata map[string]any) {
				metadata["vm_disks"] = []map[string]any{{
					keyMachine: nodeLabel, "source": "base.qcow2", keyFile: "other.qcow2",
					"copy_mode": "reflink", keySize: len(content), keySHA256: hexDigest(content),
				}}
			}
		})},
		{"journal-phase-failed", single(func(fixture *snapshotSpec) {
			fixture.files[snapshotJournalFile] = snapshotJournalBytesWith(
				fixture.id,
				fixture.cluster,
				fixture.phase,
				fixture.unix,
				map[string]any{
					"phase": "failed", "current": "kind_pki", keyLastCompleted: keyCAPIState,
				},
			)
		})},
		{"journal-complete-last-not", single(func(fixture *snapshotSpec) {
			fixture.files[snapshotJournalFile] = snapshotJournalBytesWith(
				fixture.id,
				fixture.cluster,
				fixture.phase,
				fixture.unix,
				map[string]any{keyLastCompleted: keyCAPIState},
			)
		})},
		{"journal-schema-v2", single(func(fixture *snapshotSpec) {
			fixture.files[snapshotJournalFile] = snapshotJournalBytesWith(
				fixture.id,
				fixture.cluster,
				fixture.phase,
				fixture.unix,
				map[string]any{keySchemaVersion: 2},
			)
		})},
		{"no-current", single(func(fixture *snapshotSpec) {
			fixture.currentTarget = "-"
		})},
		{"multi-damage", func() []*snapshotSpec {
			first := newSnapshotSpec(
				snapshotFixtureIDOne,
				snapshotFixtureCluster,
				"complete",
				"complete",
				snapshotFixtureUnixOne,
			)
			first.currentTarget = "-"
			first.diskOverride[etcdDbFile] = []byte("corrupt")
			second := newSnapshotSpec(
				snapshotFixtureIDTwo,
				snapshotFixtureCluster,
				"complete",
				"complete",
				snapshotFixtureUnixTwo,
			)

			return []*snapshotSpec{first, second}
		}},
	}
	for _, item := range variants {
		for _, fixture := range item.build() {
			if err := fixture.write(root, filepath.Join("snapshots", item.name)); err != nil {
				return err
			}
		}

		snapshotDir := filepath.Join(args[0], "snapshots", item.name, "store")
		if err := writeFixtureConfig(
			root,
			filepath.Join("snapshots", item.name+".yaml"),
			[2]string{
				"snapshot_dir: ~/.local/state/k8labs/snapshots",
				"snapshot_dir: " + snapshotDir,
			},
		); err != nil {
			return err
		}
	}

	return nil
}

func validationFixture(args []string) error {
	if len(args) != 2 {
		return errors.New("validation-fixture requires source and destination")
	}

	names := []string{
		"bad-network.yaml",
		"cluster.yaml",
		"dangling-template-ref.yaml",
		"image-mismatch.yaml",
		"missing-spec.yaml",
		"replica-mismatch.yaml",
		"version-drift.yaml",
	}

	// #nosec G703 -- The caller selects the isolated fixture directory.
	if err := os.MkdirAll(args[1], 0o700); err != nil {
		return err
	}

	root, err := os.OpenRoot(args[1])
	if err != nil {
		return err
	}

	defer func() { _ = root.Close() }()

	for _, name := range names {
		// #nosec G703 -- The caller supplies the fixed repository fixture directory.
		data, err := os.ReadFile(filepath.Join(args[0], name))
		if err != nil {
			return err
		}

		if err := writeFixtureFile(root, name, data); err != nil {
			return err
		}
	}

	return nil
}

func imageFixture(args []string) error {
	if len(args) != 1 {
		return errors.New("image-fixture requires work")
	}

	root, err := os.OpenRoot(args[0])
	if err != nil {
		return err
	}

	defer func() { _ = root.Close() }()

	files := []struct {
		rel  string
		data []byte
	}{
		{"images/present-imgs/base.qcow2", []byte("abc")},
		{"images/present-imgs/second.qcow2", []byte("12345")},
		{"images/present-imgs/firmware.fd", []byte("fw")},
		{"images/present-imgs/ignored.txt", []byte("ignored")},
		{"images/partial-imgs/firmware.fd", []byte("fw")},
		{"images/nonregular-imgs/firmware.fd", []byte("fw")},
		{"images/empty-imgs/firmware.fd", []byte("fw")},
		{"images/ignored-imgs/note.txt", []byte("x")},
		{"images/ignored-imgs/UP.QCOW2", []byte("upper")},
		{"images/base-only-imgs/base.qcow2", []byte("abc")},
		{"images/zero-imgs/base.qcow2", []byte{}},
		{"images/zero-imgs/firmware.fd", []byte{}},
	}
	for _, file := range files {
		if err := writeFixtureFile(root, file.rel, file.data); err != nil {
			return err
		}
	}

	if err := root.MkdirAll(filepath.Join("images", "nonregular-imgs", "base.qcow2"), 0o700); err != nil {
		return err
	}

	for _, variant := range []string{
		presentLabel, "partial", "missing", "nonregular", "empty", "ignored", "base-only", "zero",
	} {
		imageDir := filepath.Join(args[0], "images", variant+"-imgs")
		baseImage := filepath.Join(imageDir, "base.qcow2")

		firmware := filepath.Join(imageDir, "firmware.fd")
		if err := writeFixtureConfig(
			root,
			filepath.Join("images", variant+".yaml"),
			[2]string{"base_image: build/k8labs-base.qcow2", "base_image: " + baseImage},
			[2]string{"firmware: build/CLOUDHV.fd", "firmware: " + firmware},
		); err != nil {
			return err
		}
	}

	return nil
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "operation required")
		os.Exit(2)
	}

	operations := map[string]func([]string) error{
		"check":              check,
		"image":              image,
		"negative":           negative,
		"fixture":            fixture,
		"cache-fixture":      cacheFixture,
		"snapshot-fixture":   snapshotFixture,
		"image-fixture":      imageFixture,
		"validation-fixture": validationFixture,
	}

	err := errors.New("unknown operation")
	if operation := operations[os.Args[1]]; operation != nil {
		err = operation(os.Args[2:])
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
