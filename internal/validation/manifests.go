// Package validation implements offline manifest checks without a cluster.
package validation

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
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

type identifiedManifest struct {
	object   Object
	document int
}

func manifestObjectsInFile(path string) ([]identifiedManifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	dec := yaml.NewDecoder(bytes.NewReader(raw))

	var objects []identifiedManifest

	for doc := 1; ; doc++ {
		var node yaml.Node

		err = dec.Decode(&node)
		if errors.Is(err, io.EOF) {
			return objects, nil
		}

		if err != nil {
			return objects, fmt.Errorf("%s: document %d: %w", path, doc, err)
		}

		obj, skip, err := parseManifestNode(path, doc, node)
		if err != nil {
			return objects, err
		}

		if skip {
			continue
		}

		objects = append(objects, identifiedManifest{object: obj, document: doc})
	}
}

// ParseManifests validates YAML document identities across all supplied files.
// This does not claim CAPI cross-reference, topology, or admission validation.
func ParseManifests(paths []string) ([]Object, error) {
	var objects []Object

	seen := map[string]bool{}

	for _, p := range uniqueManifestPaths(paths) {
		identified, err := manifestObjectsInFile(p)
		if err != nil {
			return nil, err
		}

		for _, item := range identified {
			obj := item.object

			key := obj.Kind + "/" + obj.Metadata.Namespace + "/" + obj.Metadata.Name
			if seen[key] {
				return nil, fmt.Errorf(
					"%s: document %d: duplicate object %s is declared more than once",
					p,
					item.document,
					key,
				)
			}

			seen[key] = true

			objects = append(objects, obj)
		}
	}

	return objects, nil
}

// ParseManifestSet parses every readable identity and reports duplicate
// objects as rendered validation issues instead of aborting the scan.
func ParseManifestSet(paths []string) ([]Object, ManifestError, error) {
	var objects []Object

	duplicates := ManifestError{}
	seen := map[string]bool{}

	for _, path := range uniqueManifestPaths(paths) {
		identified, err := manifestObjectsInFile(path)
		if err != nil {
			return objects, duplicates, err
		}

		for _, item := range identified {
			obj := item.object
			objects = append(objects, obj)

			key := obj.Kind + "\x00" + obj.Metadata.Namespace + "\x00" + obj.Metadata.Name
			if seen[key] {
				display := obj.Kind + " " + obj.Metadata.Name
				duplicates = append(duplicates, fmt.Sprintf(
					"%s: %s: %s %s is declared more than once in this manifest set; a duplicate apply would reown an object another document owns",
					path,
					display,
					obj.Kind,
					obj.Metadata.Name,
				))

				continue
			}

			seen[key] = true
		}
	}

	return objects, duplicates, nil
}

func parseManifestNode(p string, doc int, node yaml.Node) (Object, bool, error) {
	if len(node.Content) == 0 || node.Content[0].Tag == "!!null" {
		return Object{}, true, nil
	}

	if node.Content[0].Kind != yaml.MappingNode {
		return Object{}, false, fmt.Errorf("%s: document %d: document is not a YAML mapping", p, doc)
	}

	var obj Object
	if err := node.Decode(&obj); err != nil {
		return Object{}, false, fmt.Errorf("%s: document %d: %w", p, doc, err)
	}

	if strings.TrimSpace(obj.APIVersion) == "" || strings.TrimSpace(obj.Kind) == "" ||
		strings.TrimSpace(obj.Metadata.Name) == "" {
		return Object{}, false, fmt.Errorf("%s: document %d: missing apiVersion, kind or metadata.name", p, doc)
	}

	return obj, false, nil
}

type manifestReference struct {
	source        sourcedObject
	location      string
	kind, name    string
	apiVersion    string
	hasAPIVersion bool
}

// CheckReferences rejects unresolved CAPI template references found in the
// supplied object set. It is a partial offline check, not admission validation.
func CheckReferences(paths []string) error {
	objects, err := loadSourcedObjects(paths)
	if err != nil {
		return err
	}

	known := knownObjects(objects)
	references := collectManifestReferences(objects)

	var issues ManifestError

	for _, reference := range references {
		if known[reference.kind+"\x00"+reference.name] {
			continue
		}

		issues = append(issues, renderIssue(reference.source, fmt.Sprintf(
			"%s references %s %q, which is not defined in this manifest set",
			reference.location,
			reference.kind,
			reference.name,
		)))
	}

	for _, reference := range references {
		if message := referenceAPIVersionIssue(reference); message != "" {
			issues = append(issues, renderIssue(reference.source, message))
		}
	}

	if len(issues) != 0 {
		return issues
	}

	return nil
}

func knownObjects(objects []sourcedObject) map[string]bool {
	known := map[string]bool{}

	for _, item := range objects {
		kind, _ := item.object[fieldKind].(string)

		name, _ := lookup(item.object, "metadata", nameKey).(string)
		if kind != "" && name != "" {
			known[kind+"\x00"+name] = true
		}
	}

	return known
}

func collectManifestReferences(objects []sourcedObject) []manifestReference {
	var references []manifestReference

	for _, item := range objects {
		kind, _ := item.object[fieldKind].(string)
		switch kind {
		case kindClusterClass:
			references = appendClusterClassReferences(item, references)
		case kindHypervisorControlPlaneTemplate:
			references = appendControlPlaneReference(item, references)
		}
	}

	return references
}

func appendClusterClassReferences(
	item sourcedObject,
	references []manifestReference,
) []manifestReference {
	for _, location := range []string{
		"spec.infrastructure",
		"spec.controlPlane",
	} {
		references = appendSectionReference(item, references, location)
	}

	if lookup(item.object, specKey, fieldControlPlane, "machineInfrastructure") != nil {
		references = appendSectionReference(
			item,
			references,
			"spec.controlPlane.machineInfrastructure",
		)
	}

	deployments, _ := lookup(item.object, specKey, "workers", "machineDeployments").([]any)
	for index := range deployments {
		for _, field := range []string{"bootstrap", "infrastructure"} {
			location := fmt.Sprintf("spec.workers.machineDeployments[%d].%s", index, field)
			references = appendSectionReference(item, references, location)
		}
	}

	return references
}

func appendSectionReference(
	item sourcedObject,
	references []manifestReference,
	location string,
) []manifestReference {
	section, _ := lookupPath(item.object, location).(map[string]any)
	reference, _ := section[fieldTemplateRef].(map[string]any)
	kind, hasKind := reference[fieldKind].(string)

	name, hasName := reference[nameKey].(string)
	if !hasKind || !hasName {
		return references
	}

	entry := manifestReference{
		source:   item,
		location: location + "." + fieldTemplateRef,
		kind:     kind,
		name:     name,
	}
	if apiVersion, ok := reference["apiVersion"].(string); ok {
		entry.apiVersion = apiVersion
		entry.hasAPIVersion = true
	}

	return append(references, entry)
}

func appendControlPlaneReference(
	item sourcedObject,
	references []manifestReference,
) []manifestReference {
	reference, _ := lookup(
		item.object,
		specKey,
		"template",
		specKey,
		"machineTemplate",
		specKey,
		"infrastructureRef",
	).(map[string]any)
	kind, hasKind := reference[fieldKind].(string)

	name, hasName := reference[nameKey].(string)
	if !hasKind || !hasName {
		return references
	}

	entry := manifestReference{
		source:   item,
		location: "spec.template.spec.machineTemplate.spec.infrastructureRef",
		kind:     kind,
		name:     name,
	}
	if apiVersion, ok := reference["apiVersion"].(string); ok {
		entry.apiVersion = apiVersion
		entry.hasAPIVersion = true
	} else if group, ok := reference["apiGroup"].(string); ok {
		entry.apiVersion = group + "/"
		entry.hasAPIVersion = true
	}

	return append(references, entry)
}

func referenceAPIVersionIssue(reference manifestReference) string {
	if !reference.hasAPIVersion {
		return fmt.Sprintf("%s must name a provider apiVersion or apiGroup", reference.location)
	}

	group, _, hasSlash := strings.Cut(reference.apiVersion, "/")
	if hasSlash && strings.TrimSpace(group) != "" {
		return ""
	}

	return fmt.Sprintf(
		"%s apiVersion/apiGroup %q must name a provider group, such as infrastructure.cluster.x-k8s.io/v1alpha1",
		reference.location,
		reference.apiVersion,
	)
}

func lookupPath(value any, path string) any {
	current := value

	for _, segment := range strings.Split(path, ".") {
		key, index, hasIndex := strings.Cut(segment, "[")
		if hasIndex {
			index = strings.TrimSuffix(index, "]")
		}

		mapping, ok := current.(map[string]any)
		if !ok {
			return nil
		}

		current, ok = mapping[key]
		if !ok {
			return nil
		}

		if hasIndex {
			items, ok := current.([]any)
			if !ok {
				return nil
			}

			number, err := strconv.Atoi(index)
			if err != nil || number < 0 || number >= len(items) {
				return nil
			}

			current = items[number]
		}
	}

	return current
}

func manifestDisplayID(object map[string]any) string {
	kind, hasKind := object[fieldKind].(string)

	name, hasName := lookup(object, "metadata", nameKey).(string)
	switch {
	case hasKind && hasName:
		return kind + " " + name
	case hasKind:
		return kind
	case hasName:
		return "<missing kind> " + name
	default:
		return "<unnamed document>"
	}
}

func renderIssue(item sourcedObject, message string) string {
	object := manifestDisplayID(item.object)
	if object == "" {
		return item.path + ": " + message
	}

	return fmt.Sprintf("%s: %s: %s", item.path, object, message)
}
