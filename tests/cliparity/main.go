// Command cliparity supports the offline CLI regression script using Go only.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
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
	if len(lines) != 63 {
		return golden{}, 0, 0, errors.New("fixture must contain exactly 63 cases")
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
	case "status":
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
	for _, tc := range []struct{ name, source, old, new string }{{"schema", c, "schema_version: 1", "schema_version: 99"}, {"default", c, "default_cluster: k8labs", "default_cluster: missing"}, {"bridge", c, "bridge_name: k8sbr0", `bridge_name: ""`}, {"label", m, "cluster.x-k8s.io/cluster-name: k8labs", "cluster.x-k8s.io/cluster-name: wrong"}, {"class", m, "class: default-worker\n          replicas:", "class: no-such\n          replicas:"}, {"negative-replicas", m, "replicas: 1", "replicas: -1"}, {"zero-machine", m, "cpu: 2", "cpu: 0"}, {"wrong-version", m, "version: v1.37.0", "version: v1.36.0"}, {"empty-selector", m, "cluster.x-k8s.io/cluster-name: k8labs", `cluster.x-k8s.io/cluster-name: ""`}, {"wrong-image", m, "/host-state/images/k8labs-base.qcow2", "/host-state/images/wrong.qcow2"}} {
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
	for _, f := range []struct{ name, data string }{{etcdDbFile, "example"}, {kindYAMLFile, "kind: Cluster"}, {"capi.json", "{}"}, {"journal.json", journal}} {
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
			"capi_state":  "capi.json",
			"journal":     "journal.json",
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
			"node":          "node",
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
	default:
		err = errors.New("unknown operation")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
