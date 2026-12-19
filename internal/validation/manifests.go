// Package validation implements offline manifest checks without a cluster.
package validation

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

type Object struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	Metadata   struct {
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	} `yaml:"metadata"`
}

func uniqueManifestPaths(paths []string) []string {
	if len(paths) < 2 {
		return paths
	}
	seen := make(map[string]bool, len(paths))
	unique := make([]string, 0, len(paths))
	for _, path := range paths {
		if seen[path] {
			continue
		}
		seen[path] = true
		unique = append(unique, path)
	}
	return unique
}

// ParseManifests validates YAML document identities across all supplied files.
// This does not claim CAPI cross-reference, topology, or admission validation.
func ParseManifests(paths []string) ([]Object, error) {
	var objects []Object
	seen := map[string]bool{}
	for _, p := range uniqueManifestPaths(paths) {
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		dec := yaml.NewDecoder(f)
		for doc := 1; ; doc++ {
			var node yaml.Node
			err = dec.Decode(&node)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				_ = f.Close()
				return nil, fmt.Errorf("%s document %d: %w", p, doc, err)
			}
			obj, skip, err := parseManifestNode(p, doc, node)
			if err != nil {
				_ = f.Close()
				return nil, err
			}
			if skip {
				continue
			}
			key := obj.Kind + "/" + obj.Metadata.Namespace + "/" + obj.Metadata.Name
			if seen[key] {
				_ = f.Close()
				return nil, fmt.Errorf(
					"%s document %d: duplicate object %s is declared more than once",
					p,
					doc,
					key,
				)
			}
			seen[key] = true
			objects = append(objects, obj)
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
	}
	return objects, nil
}

func parseManifestNode(p string, doc int, node yaml.Node) (Object, bool, error) {
	if len(node.Content) == 0 || node.Content[0].Tag == "!!null" {
		return Object{}, true, nil
	}
	var obj Object
	if err := node.Decode(&obj); err != nil {
		return Object{}, false, fmt.Errorf("%s document %d: %w", p, doc, err)
	}
	if strings.TrimSpace(obj.APIVersion) == "" || strings.TrimSpace(obj.Kind) == "" ||
		strings.TrimSpace(obj.Metadata.Name) == "" {
		return Object{}, false, fmt.Errorf("%s document %d: missing apiVersion, kind or metadata.name", p, doc)
	}
	return obj, false, nil
}

type manifestReferenceKey struct {
	kind, name, namespace string
}

type manifestReferenceIndex struct {
	known map[manifestReferenceKey]string
}

// CheckReferences rejects unresolved CAPI template references found in the
// supplied object set. It is a partial offline check, not admission validation.
func CheckReferences(paths []string) error {
	known, objects, err := loadManifestReferences(paths)
	if err != nil {
		return err
	}
	idx := manifestReferenceIndex{known: known}
	var issues ManifestError
	for _, o := range objects {
		meta, _ := o["metadata"].(map[string]any)
		ns, _ := meta["namespace"].(string)
		kind, _ := o[fieldKind].(string)
		idx.walk(o, ns, kind, &issues)
	}
	if len(issues) != 0 {
		sort.Strings(issues)
		return issues
	}
	return nil
}

func loadManifestReferences(
	paths []string,
) (known map[manifestReferenceKey]string, objects []map[string]any, result error) {
	known = map[manifestReferenceKey]string{}
	for _, path := range uniqueManifestPaths(paths) {
		if err := loadManifestReferenceObjects(path, known, &objects); err != nil {
			return nil, nil, err
		}
	}
	return known, objects, nil
}

func loadManifestReferenceObjects(
	path string,
	known map[manifestReferenceKey]string,
	objects *[]map[string]any,
) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(f)
	for {
		var raw map[string]any
		err = dec.Decode(&raw)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			_ = f.Close()
			return err
		}
		if len(raw) == 0 {
			continue
		}
		meta, _ := raw["metadata"].(map[string]any)
		kind, _ := raw[fieldKind].(string)
		name, _ := meta[nameKey].(string)
		ns, _ := meta["namespace"].(string)
		if kind == "" || name == "" {
			_ = f.Close()
			return fmt.Errorf("missing object identity")
		}
		api, _ := raw["apiVersion"].(string)
		if api == "" {
			_ = f.Close()
			return fmt.Errorf("missing apiVersion")
		}
		known[manifestReferenceKey{kind: kind, name: name, namespace: ns}] = api
		*objects = append(*objects, raw)
	}
	return f.Close()
}

func (idx manifestReferenceIndex) walk(v any, namespace, sourceKind string, issues *ManifestError) {
	switch x := v.(type) {
	case map[string]any:
		idx.walkMap(x, namespace, sourceKind, issues)
	case []any:
		idx.walkSlice(x, namespace, sourceKind, issues)
	}
}

func (idx manifestReferenceIndex) walkMap(
	x map[string]any,
	namespace, sourceKind string,
	issues *ManifestError,
) {
	for k, value := range x {
		if k == fieldTemplateRef || k == "infrastructureRef" {
			if err := idx.checkReference(value, namespace, sourceKind, k); err != nil {
				*issues = append(*issues, err.Error())
			}
		}
		idx.walk(value, namespace, sourceKind, issues)
	}
}

func (idx manifestReferenceIndex) walkSlice(
	items []any,
	namespace, sourceKind string,
	issues *ManifestError,
) {
	for _, item := range items {
		idx.walk(item, namespace, sourceKind, issues)
	}
}

func (idx manifestReferenceIndex) checkReference(value any, namespace, sourceKind, key string) error {
	r, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("%s is not a mapping", key)
	}
	if inner, ok := r[fieldTemplateRef].(map[string]any); ok {
		r = inner
	}
	kind, _ := r[fieldKind].(string)
	name, _ := r[nameKey].(string)
	if err := validateInfrastructureReference(sourceKind, key, r); err != nil {
		return err
	}
	namespace = referenceNamespace(namespace, r)
	return idx.validateReference(kind, name, namespace, r, key)
}

func referenceNamespace(namespace string, r map[string]any) string {
	if value, ok := r["namespace"].(string); ok && value != "" {
		return value
	}
	return namespace
}

func (idx manifestReferenceIndex) validateReference(
	kind, name, namespace string,
	r map[string]any,
	key string,
) error {
	if kind == "" || name == "" {
		return fmt.Errorf("incomplete %s", key)
	}
	actual, exists := idx.known[manifestReferenceKey{kind: kind, name: name, namespace: namespace}]
	if !exists {
		return fmt.Errorf("%s references %s %s, which is not defined in this manifest set", key, kind, name)
	}
	if api, ok := r["apiVersion"].(string); ok && api != actual {
		return fmt.Errorf("reference apiVersion mismatch for %s/%s", kind, name)
	}
	if group, ok := r["apiGroup"].(string); ok && !strings.HasPrefix(actual, group+"/") {
		return fmt.Errorf("reference apiGroup mismatch for %s/%s", kind, name)
	}
	return nil
}

func validateInfrastructureReference(sourceKind, k string, r map[string]any) error {
	if k == "infrastructureRef" && sourceKind == kindHypervisorControlPlaneTemplate {
		version, hasVersion := r["apiVersion"].(string)
		if !hasVersion {
			if group, ok := r["apiGroup"].(string); ok {
				version = group + "/"
			}
		}
		group, _, ok := strings.Cut(version, "/")
		if !ok || strings.TrimSpace(group) == "" {
			return fmt.Errorf("%s must name a provider group", k)
		}
	}
	return nil
}
