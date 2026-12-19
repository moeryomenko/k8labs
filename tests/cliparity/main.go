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
	if len(lines) != 105 {
		return golden{}, 0, 0, errors.New("fixture must contain exactly 105 cases")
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

	return writeNegativeFixtures(args[0], config, manifest)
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
		"schema_version": 2,
		"id":             id,
		"cluster":        "k8labs",
		"kind_cluster":   kindLabel,
		"created_at":     123,
		"status":         "complete",
		"tool_version":   "test",
		"paths": map[string]string{
			etcdLabel:     etcdDbFile,
			"kind_config": kindYAMLFile,
			"capi_state":  snapshotCAPIFile,
			"journal":     snapshotJournalFile,
		},
		etcdLabel: map[string]any{
			"file":           etcdDbFile,
			"member":         "m",
			"peer_url":       "p",
			"endpoint":       "e",
			"revision":       1,
			"keys":           1,
			"size":           7,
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
		"sha256":     data.artifactSHA,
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

	return writeCacheConfigBlob(root, base, variant, data)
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

	blob := filepath.Join(base, "oci", "kind-node", "blobs", "sha256", data.configHex)

	return writeFixtureFile(root, blob, data.configBlob)
}

type snapshotRecord struct {
	Name string `json:"name"`
	Size int    `json:"size"`
	SHA  string `json:"sha256"`
}

type snapshotSpec struct {
	id             string
	cluster        string
	unix           uint64
	phase          string
	status         string
	order          []string
	files          map[string][]byte
	diskOverride   map[string][]byte
	omitFiles      map[string]bool
	omitRecords    map[string]bool
	omitMetadata   bool
	overlayBacking string
	currentTarget  string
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

func (fixture *snapshotSpec) write(root *os.Root, storeBase string) error {
	snapRel := filepath.Join(storeBase, "store", fixture.cluster, "snapshots", fixture.id)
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

	return nil
}

func writeSnapshotMetadata(root *os.Root, fixture *snapshotSpec, snapRel string) error {
	if fixture.omitMetadata {
		return nil
	}

	metadata := map[string]any{
		"schema_version": 2,
		"id":             fixture.id,
		"cluster":        fixture.cluster,
		"kind_cluster":   kindLabel,
		"created_at":     fixture.unix,
		"status":         fixture.status,
		"tool_version":   "test",
		"paths": map[string]string{
			"etcd":        etcdDbFile,
			"kind_config": kindYAMLFile,
			"capi_state":  snapshotCAPIFile,
			"journal":     snapshotJournalFile,
		},
		"etcd": map[string]any{
			"file": etcdDbFile, "member": "m", "peer_url": "p", "endpoint": "e",
			"revision": 1, "keys": 1, "size": 7, "server_version": "v",
		},
		"kind": map[string]any{
			"name": kindLabel, "node": nodeLabel, "config_file": kindYAMLFile,
			"config_sha256": hexDigest(fixture.files[kindYAMLFile]),
		},
		"restore_path": etcdLabel,
		"files":        snapshotRecords(fixture),
	}

	encoded, err := json.Marshal(metadata)
	if err != nil {
		return err
	}

	return writeFixtureFile(root, filepath.Join(snapRel, "metadata.json"), encoded)
}

func writeSnapshotOverlay(root *os.Root, fixture *snapshotSpec, storeBase string) error {
	if fixture.overlayBacking == "" {
		return nil
	}

	overlay := filepath.Join(storeBase, "store", fixture.cluster, "overlay", "disk.qcow2")

	return writeFixtureFile(root, overlay, qcowOverlay(fixture.overlayBacking))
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

	variants := []variant{
		{"valid", func() []*snapshotSpec {
			return []*snapshotSpec{
				newSnapshotSpec(snapshotFixtureIDOne, snapshotFixtureCluster, "complete", "complete", snapshotFixtureUnixOne),
			}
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
	}
	for _, file := range files {
		if err := writeFixtureFile(root, file.rel, file.data); err != nil {
			return err
		}
	}

	if err := root.MkdirAll(filepath.Join("images", "nonregular-imgs", "base.qcow2"), 0o700); err != nil {
		return err
	}

	for _, variant := range []string{presentLabel, "partial", "missing", "nonregular"} {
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

	var err error

	switch os.Args[1] {
	case "check":
		err = check(os.Args[2:])
	case "image":
		err = image(os.Args[2:])
	case "negative":
		err = negative(os.Args[2:])
	case "fixture":
		err = fixture(os.Args[2:])
	case "cache-fixture":
		err = cacheFixture(os.Args[2:])
	case "snapshot-fixture":
		err = snapshotFixture(os.Args[2:])
	case "image-fixture":
		err = imageFixture(os.Args[2:])
	default:
		err = errors.New("unknown operation")
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
