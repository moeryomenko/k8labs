// Package addons builds deterministic CAPI resource-set payloads offline.
package addons

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

const (
	DefaultLimit    = 900 * 1024
	resourceSetType = "addons.cluster.x-k8s.io/resource-set"
)

type entry struct {
	key  string
	data []byte
	size int
}
type metadata struct {
	Name      string `yaml:"name"`
	Namespace string `yaml:"namespace"`
}
type secret struct {
	APIVersion string            `yaml:"apiVersion"`
	Kind       string            `yaml:"kind"`
	Metadata   metadata          `yaml:"metadata"`
	Type       string            `yaml:"type"`
	Data       map[string]string `yaml:"data"`
}
type resource struct {
	Kind string `yaml:"kind"`
	Name string `yaml:"name"`
}
type crs struct {
	APIVersion string   `yaml:"apiVersion"`
	Kind       string   `yaml:"kind"`
	Metadata   metadata `yaml:"metadata"`
	Spec       struct {
		ClusterSelector struct {
			MatchLabels map[string]string `yaml:"matchLabels"`
		} `yaml:"clusterSelector"`
		Resources []resource `yaml:"resources"`
	} `yaml:"spec"`
}

type addonWalker struct {
	dir       string
	input     *os.Root
	recursive bool
	keys      map[string]bool
	entries   []entry
}

func (w *addonWalker) walk(path string, d fs.DirEntry, err error) error {
	if err != nil {
		return err
	}

	if path != w.dir && d.IsDir() {
		if !w.recursive {
			return filepath.SkipDir
		}
	}

	if d.IsDir() {
		return nil
	}

	if !d.Type().IsRegular() {
		return fmt.Errorf("nonregular addon input %s", path)
	}

	if filepath.Ext(path) != ".yaml" {
		return nil
	}

	return w.add(path)
}

func (w *addonWalker) add(path string) error {
	relative, err := filepath.Rel(w.dir, path)
	if err != nil {
		return err
	}

	key := strings.ReplaceAll(filepath.ToSlash(relative), "/", "--")
	if w.keys[key] {
		return fmt.Errorf("duplicate canonical key %s", key)
	}

	w.keys[key] = true

	data, err := w.input.ReadFile(relative)
	if err != nil {
		return err
	}

	w.entries = append(w.entries, entry{key: key, data: data, size: base64.StdEncoding.EncodedLen(len(data))})

	return nil
}

func discover(root, addon string, recursive bool) ([]entry, error) {
	dir := filepath.Join(root, addon)

	input, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}

	defer func() { _ = input.Close() }()

	walker := &addonWalker{dir: dir, input: input, recursive: recursive, keys: map[string]bool{}}
	if err := filepath.WalkDir(dir, walker.walk); err != nil {
		return nil, err
	}

	if len(walker.entries) == 0 {
		return nil, fmt.Errorf("no YAML files under %s", dir)
	}

	entries := walker.entries
	sort.Slice(entries, func(i, j int) bool { return entries[i].key < entries[j].key })

	return entries, nil
}
func encode(v any) ([]byte, error) { return yaml.Marshal(v) }

// Generate returns output files without writing to the source or output trees.
func Generate(root string, limit int, cluster string) (map[string][]byte, error) {
	if limit <= 0 || cluster == "" {
		return nil, errors.New("positive cilium limit and cluster name required")
	}

	files := map[string][]byte{}

	for _, addon := range []string{"rbac", "coredns", ciliumLabel} {
		entries, err := discover(root, addon, addon == ciliumLabel)
		if err != nil {
			return nil, err
		}

		names, namesErr := writeAddonSecrets(limit, files, addon, entries)
		if namesErr != nil {
			return nil, namesErr
		}

		doc := crs{
			APIVersion: "addons.cluster.x-k8s.io/v1beta2",
			Kind:       "ClusterResourceSet",
			Metadata:   metadata{Name: addon + "-crs", Namespace: "default"},
		}

		doc.Spec.ClusterSelector.MatchLabels = map[string]string{"cluster.x-k8s.io/cluster-name": cluster}
		for _, name := range names {
			doc.Spec.Resources = append(doc.Spec.Resources, resource{Kind: "Secret", Name: name})
		}

		encoded, err := encode(doc)
		if err != nil {
			return nil, err
		}

		files[addon+"-crs.yaml"] = encoded
	}

	return files, nil
}

func writeAddonSecrets(limit int, files map[string][]byte, addon string, entries []entry) ([]string, error) {
	groups := [][]entry{}
	if addon != ciliumLabel {
		groups = append(groups, entries)
	} else {
		var size int
		for _, v := range entries {
			if v.size > limit {
				return nil, fmt.Errorf("manifest %s exceeds cilium limit", v.key)
			}

			if len(groups) == 0 || size+v.size > limit {
				groups = append(groups, []entry{})
				size = 0
			}

			last := len(groups) - 1
			groups[last] = append(groups[last], v)
			size += v.size
		}
	}

	names := []string{}

	for i, g := range groups {
		name := addon + "-manifests"
		if addon == ciliumLabel {
			name = fmt.Sprintf("%s-%d", name, i+1)
		}

		names = append(names, name)

		data := map[string]string{}
		for _, v := range g {
			data[v.key] = base64.StdEncoding.EncodeToString(v.data)
		}

		encoded, err := encode(
			secret{
				APIVersion: "v1",
				Kind:       "Secret",
				Metadata:   metadata{Name: name, Namespace: "default"},
				Type:       resourceSetType,
				Data:       data,
			},
		)
		if err != nil {
			return nil, err
		}

		files[name+".yaml"] = encoded
	}

	return names, nil
}

func decodeDocument(raw []byte, target *any) error {
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(target); err != nil {
		return err
	}

	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("extra YAML document")
	}

	return nil
}

// Check compares the full YAML file set and semantic contents without writes.
func Check(dir string, expected map[string][]byte) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}

	return checkDirectoryEntries(dir, expected, entries)
}

func checkDirectoryEntries(dir string, expected map[string][]byte, entries []os.DirEntry) error {
	seen := map[string]bool{}

	for _, e := range entries {
		if filepath.Ext(e.Name()) != ".yaml" {
			continue
		}

		if !e.Type().IsRegular() {
			return fmt.Errorf("invalid generated path %s", e.Name())
		}

		want, ok := expected[e.Name()]
		if !ok {
			return fmt.Errorf("unexpected generated file %s", e.Name())
		}

		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return err
		}

		var a, b any
		if decodeDocument(raw, &a) != nil || decodeDocument(want, &b) != nil || !reflect.DeepEqual(a, b) {
			return fmt.Errorf("content mismatch: %s", e.Name())
		}

		seen[e.Name()] = true
	}

	if len(seen) != len(expected) {
		return errors.New("missing generated YAML files")
	}

	return nil
}

// Write publishes generated files; existing symlinks are refused.
func Write(dir string, files map[string][]byte) error {
	names, namesErr := prepareOutputDirectory(dir, files)
	if namesErr != nil {
		return namesErr
	}

	sort.Strings(names)

	for _, name := range names {
		if err := writeGeneratedFile(dir, name, files[name]); err != nil {
			return err
		}
	}

	return nil
}

func writeGeneratedFile(dir, name string, data []byte) error {
	path := filepath.Join(dir, name)
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("unsafe generated path %s", name)
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}

	f, err := os.CreateTemp(dir, ".addons-")
	if err != nil {
		return err
	}

	tmp := f.Name()

	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}

	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}

	if err == nil {
		err = os.Rename(tmp, path)
	}

	if err != nil {
		return errors.Join(err, os.Remove(tmp))
	}

	return nil
}

func prepareOutputDirectory(dir string, files map[string][]byte) ([]string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}

	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("invalid output directory")
	}

	names := make([]string, 0, len(files))
	for name := range files {
		if filepath.Base(name) != name || name == "." {
			return nil, errors.New("invalid generated filename")
		}

		names = append(names, name)
	}

	return names, nil
}
