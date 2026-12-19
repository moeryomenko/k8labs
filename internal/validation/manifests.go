// Package validation implements offline manifest checks without a cluster.
package validation

import (
	"errors"
	"fmt"
	"io"
	"os"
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

// ParseManifests validates YAML document identities across all supplied files.
// This does not claim CAPI cross-reference, topology, or admission validation.
func ParseManifests(paths []string) ([]Object, error) {
	var objects []Object
	seen := map[string]bool{}
	for _, p := range paths {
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
			if len(node.Content) == 0 || node.Content[0].Tag == "!!null" {
				continue
			}
			var obj Object
			if err = node.Decode(&obj); err != nil {
				_ = f.Close()
				return nil, fmt.Errorf("%s document %d: %w", p, doc, err)
			}
			if strings.TrimSpace(obj.APIVersion) == "" || strings.TrimSpace(obj.Kind) == "" ||
				strings.TrimSpace(obj.Metadata.Name) == "" {
				_ = f.Close()
				return nil, fmt.Errorf("%s document %d: missing apiVersion, kind or metadata.name", p, doc)
			}
			key := obj.Kind + "/" + obj.Metadata.Namespace + "/" + obj.Metadata.Name
			if seen[key] {
				_ = f.Close()
				return nil, fmt.Errorf("%s document %d: duplicate object %s", p, doc, key)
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

// CheckReferences rejects unresolved CAPI template references found in the
// supplied object set. It is a partial offline check, not admission validation.
func CheckReferences(paths []string) error {
	type ref struct{ kind, name, namespace string }
	known := map[ref]string{}
	var objects []map[string]any
	for _, p := range paths {
		f, err := os.Open(p)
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
			known[ref{kind, name, ns}] = api
			objects = append(objects, raw)
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	var walk func(any, string, string) error
	walk = func(v any, namespace, sourceKind string) error {
		switch x := v.(type) {
		case map[string]any:
			for k, value := range x {
				if k == fieldTemplateRef || k == "infrastructureRef" {
					r, ok := value.(map[string]any)
					if !ok {
						return fmt.Errorf("%s is not a mapping", k)
					}
					if inner, ok := r[fieldTemplateRef].(map[string]any); ok {
						r = inner
					}
					kind, _ := r[fieldKind].(string)
					name, _ := r[nameKey].(string)
					if err := validateInfrastructureReference(sourceKind, k, r); err != nil {
						return err
					}
					ns := namespace
					if v, ok := r["namespace"].(string); ok && v != "" {
						ns = v
					}
					if kind == "" || name == "" {
						return fmt.Errorf("incomplete %s", k)
					}
					actual, exists := known[ref{kind, name, ns}]
					if !exists {
						return fmt.Errorf("unresolved %s %s/%s", k, kind, name)
					}
					if api, ok := r["apiVersion"].(string); ok && api != actual {
						return fmt.Errorf("reference apiVersion mismatch for %s/%s", kind, name)
					}
					if group, ok := r["apiGroup"].(string); ok && !strings.HasPrefix(actual, group+"/") {
						return fmt.Errorf("reference apiGroup mismatch for %s/%s", kind, name)
					}
				}
				if err := walk(value, namespace, sourceKind); err != nil {
					return err
				}
			}
		case []any:
			for _, item := range x {
				if err := walk(item, namespace, sourceKind); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, o := range objects {
		meta, _ := o["metadata"].(map[string]any)
		ns, _ := meta["namespace"].(string)
		kind, _ := o[fieldKind].(string)
		if err := walk(o, ns, kind); err != nil {
			return err
		}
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
