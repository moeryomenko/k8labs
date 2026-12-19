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

type manifestDocument struct {
	path     string
	document int
	value    map[string]any
	root     *yaml.Node
}

func (m manifestDocument) displayID() string {
	return manifestDisplayID(m.value)
}

func (m manifestDocument) kind() string {
	kind, _ := m.value[fieldKind].(string)
	return kind
}

func (m manifestDocument) name() string {
	name, _ := lookup(m.value, "metadata", nameKey).(string)
	return name
}

func (m manifestDocument) namespace() (string, bool) {
	namespace, ok := lookup(m.value, "metadata", "namespace").(string)
	return namespace, ok
}

func (m manifestDocument) labels() map[string]string {
	labels := map[string]string{}

	raw, _ := lookup(m.value, "metadata", "labels").(map[string]any)
	for key, value := range raw {
		text, ok := value.(string)
		if !ok {
			continue
		}

		labels[key] = text
	}

	return labels
}

func (m manifestDocument) clusterNameLabel() (string, bool) {
	label, ok := m.labels()["cluster.x-k8s.io/cluster-name"]
	return label, ok
}

func (m manifestDocument) lookup(path string) any {
	value, _ := lookupPathValue(m.value, path)
	return value
}

func (m manifestDocument) mappingOrder(path string) []string {
	node := m.root
	if node == nil {
		return nil
	}

	for _, segment := range strings.Split(path, ".") {
		node = unwrapAliasNode(node)
		if node == nil || node.Kind != yaml.MappingNode {
			return nil
		}

		node = mappingChildNode(node, segment)
	}

	node = unwrapAliasNode(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}

	keys := make([]string, 0, len(node.Content)/2)

	for index := 0; index+1 < len(node.Content); index += 2 {
		keyNode := unwrapAliasNode(node.Content[index])
		if keyNode == nil || keyNode.Kind != yaml.ScalarNode {
			continue
		}

		keys = append(keys, keyNode.Value)
	}

	return keys
}

func unwrapAliasNode(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.AliasNode {
		node = node.Alias
	}

	return node
}

func mappingChildNode(node *yaml.Node, key string) *yaml.Node {
	for index := 0; index+1 < len(node.Content); index += 2 {
		keyNode := unwrapAliasNode(node.Content[index])
		if keyNode != nil && keyNode.Kind == yaml.ScalarNode && keyNode.Value == key {
			return node.Content[index+1]
		}
	}

	return nil
}

type identifiedManifest struct {
	object   Object
	document int
}

func manifestFromObject(
	path string,
	document int,
	value any,
) (manifest manifestDocument, problems []string) {
	mapping, ok := value.(map[string]any)
	if !ok {
		return manifestDocument{}, []string{"document is not a YAML mapping"}
	}

	apiVersion, hasAPIVersion := mapping["apiVersion"].(string)
	if !hasAPIVersion || strings.TrimSpace(apiVersion) == "" {
		problems = append(problems, "apiVersion is missing or empty")
	}

	kind, hasKind := mapping[fieldKind].(string)
	if !hasKind || strings.TrimSpace(kind) == "" {
		problems = append(problems, "kind is missing or empty")
	}

	metadata, _ := mapping["metadata"].(map[string]any)

	name, hasName := metadata[nameKey].(string)
	if !hasName || strings.TrimSpace(name) == "" {
		problems = append(problems, "metadata.name is missing or empty")
	}

	return manifestDocument{path: path, document: document, value: mapping}, problems
}

func (m manifestDocument) object() Object {
	var object Object

	object.APIVersion, _ = m.value["apiVersion"].(string)
	object.Kind = m.kind()
	object.Metadata.Name = m.name()
	object.Metadata.Namespace, _ = m.namespace()

	return object
}

type yamlDocumentParser struct {
	path    string
	decoder *yaml.Decoder
	index   int
}

func (p *yamlDocumentParser) next() (
	manifest manifestDocument,
	found, done bool,
	problems []string,
	err error,
) {
	var node yaml.Node

	err = p.decoder.Decode(&node)
	if errors.Is(err, io.EOF) {
		return manifestDocument{}, false, true, nil, nil
	}

	if err != nil {
		p.index++

		return manifestDocument{}, false, false, nil, fmt.Errorf(
			"%s: document %d: %w",
			p.path,
			p.index,
			err,
		)
	}

	document := p.index
	p.index++

	root := unwrapDocumentNode(&node)
	if root == nil || (root.Kind == yaml.ScalarNode && root.Tag == "!!null") {
		return manifestDocument{}, false, false, nil, nil
	}

	anchors := map[*yaml.Node]bool{}
	collectAnchors(root, anchors)

	value, err := nodeToValue(root, anchors, "")
	if err != nil {
		return manifestDocument{}, false, false, nil, fmt.Errorf(
			"%s: document %d: %w",
			p.path,
			p.index,
			err,
		)
	}

	parsed, identityProblems := manifestFromObject(p.path, document, value)
	if len(identityProblems) != 0 {
		return manifestDocument{}, false, false, identityProblems, nil
	}

	parsed.root = root

	return parsed, true, false, nil, nil
}

func unwrapDocumentNode(node *yaml.Node) *yaml.Node {
	if node != nil && node.Kind == yaml.DocumentNode {
		if len(node.Content) == 0 {
			return nil
		}

		return node.Content[0]
	}

	return node
}

func collectAnchors(node *yaml.Node, anchors map[*yaml.Node]bool) {
	if node == nil {
		return
	}

	if node.Kind == yaml.AliasNode {
		return
	}

	if node.Anchor != "" {
		anchors[node] = true
	}

	for _, child := range node.Content {
		collectAnchors(child, anchors)
	}
}

func nodeToValue(node *yaml.Node, anchors map[*yaml.Node]bool, path string) (any, error) {
	node = unwrapAliasNodeResolved(node, anchors)
	if node == nil {
		return nil, nil
	}

	if node.Kind == yaml.AliasNode {
		return nil, fmt.Errorf("unknown anchor at line %d column %d", node.Line, node.Column)
	}

	switch node.Kind {
	case yaml.MappingNode:
		return mappingNodeToValue(node, anchors, path)
	case yaml.SequenceNode:
		return sequenceNodeToValue(node, anchors, path)
	case yaml.ScalarNode:
		var value any

		if err := node.Decode(&value); err != nil {
			return nil, err
		}

		return value, nil
	default:
		return nil, nil
	}
}

func unwrapAliasNodeResolved(node *yaml.Node, anchors map[*yaml.Node]bool) *yaml.Node {
	if node == nil || node.Kind != yaml.AliasNode {
		return node
	}

	if node.Alias == nil || !anchors[node.Alias] {
		return node
	}

	return unwrapAliasNodeResolved(node.Alias, anchors)
}

func mappingNodeToValue(
	node *yaml.Node,
	anchors map[*yaml.Node]bool,
	path string,
) (any, error) {
	if node.Kind == yaml.AliasNode {
		return nil, fmt.Errorf("unknown anchor at line %d column %d", node.Line, node.Column)
	}

	mapping := make(map[string]any, len(node.Content)/2)
	positions := make(map[string][2]int, len(node.Content)/2)

	for index := 0; index+1 < len(node.Content); index += 2 {
		keyNode, valueNode := node.Content[index], node.Content[index+1]

		rawKey, err := nodeToValue(keyNode, anchors, path)
		if err != nil {
			return nil, err
		}

		key, ok := rawKey.(string)
		if !ok {
			continue
		}

		if position, exists := positions[key]; exists {
			if path == "" {
				return nil, fmt.Errorf("duplicate entry with key %q", key)
			}

			return nil, fmt.Errorf(
				"%sduplicate entry with key %q at line %d column %d",
				duplicatePathPrefix(path),
				key,
				position[0],
				position[1],
			)
		}

		positions[key] = [2]int{keyNode.Line, keyNode.Column}

		value, err := nodeToValue(valueNode, anchors, childPath(path, key))
		if err != nil {
			return nil, err
		}

		mapping[key] = value
	}

	return mapping, nil
}

func duplicatePathPrefix(path string) string {
	if path == "" {
		return ""
	}

	return path + ": "
}

func childPath(path, key string) string {
	if path == "" {
		return key
	}

	return path + "." + key
}

func sequenceNodeToValue(
	node *yaml.Node,
	anchors map[*yaml.Node]bool,
	path string,
) (any, error) {
	values := make([]any, 0, len(node.Content))

	for index, child := range node.Content {
		value, err := nodeToValue(child, anchors, path+"["+strconv.Itoa(index)+"]")
		if err != nil {
			return nil, err
		}

		values = append(values, value)
	}

	return values, nil
}

const (
	utf8BOM               = "\xef\xbb\xbf"
	bomManifestDiagnostic = "document 2: did not find expected <document start> at line 2 column 1"
)

func parseFileDocuments(path string, raw []byte) ([]manifestDocument, ManifestError) {
	if bytes.HasPrefix(raw, []byte(utf8BOM)) {
		return nil, ManifestError{fmt.Sprintf("%s: %s", path, bomManifestDiagnostic)}
	}

	parser := yamlDocumentParser{path: path, decoder: yaml.NewDecoder(bytes.NewReader(raw))}

	var (
		documents []manifestDocument
		problems  ManifestError
	)

	for {
		manifest, found, done, msgs, err := parser.next()
		if err != nil {
			return nil, ManifestError{err.Error()}
		}

		if done {
			return documents, problems
		}

		if len(msgs) != 0 {
			for _, message := range msgs {
				problems = append(problems, fmt.Sprintf(
					"%s: document %d: %s",
					path,
					parser.index,
					message,
				))
			}

			continue
		}

		if !found {
			continue
		}

		documents = append(documents, manifest)
	}
}

type parsedManifestSet struct {
	files     []string
	manifests []manifestDocument
	problems  ManifestError
}

func parseManifestSetFiles(paths []string) (parsedManifestSet, error) {
	var parsed parsedManifestSet

	for _, path := range uniqueManifestPaths(paths) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return parsed, err
		}

		parsed.files = append(parsed.files, path)

		documents, problems := parseFileDocuments(path, raw)
		parsed.problems = append(parsed.problems, problems...)
		parsed.manifests = append(parsed.manifests, documents...)
	}

	return parsed, nil
}

func manifestObjectsInFile(path string) ([]identifiedManifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	documents, problems := parseFileDocuments(path, raw)
	identified := make([]identifiedManifest, 0, len(documents))

	for _, document := range documents {
		identified = append(identified, identifiedManifest{
			object:   document.object(),
			document: document.document + 1,
		})
	}

	if len(problems) != 0 {
		return identified, errors.New(problems[0])
	}

	return identified, nil
}

// ParseManifests validates YAML document identities across all supplied files.
// This does not claim CAPI cross-reference, topology, or admission validation.
func ParseManifests(paths []string) ([]Object, error) {
	parsed, err := parseManifestSetFiles(paths)
	if err != nil {
		return nil, err
	}

	if len(parsed.problems) != 0 {
		return nil, parsed.problems
	}

	manifests := parsed.manifests

	if issues := duplicateIssues(manifests); len(issues) != 0 {
		return nil, issues
	}

	objects := make([]Object, 0, len(manifests))
	for _, manifest := range manifests {
		objects = append(objects, manifest.object())
	}

	return objects, nil
}

// ParseManifestSetDetailed parses identities and duplicates without aborting
// on document-level problems.
func ParseManifestSetDetailed(
	paths []string,
) (objects []Object, problems, duplicates ManifestError, err error) {
	parsed, err := parseManifestSetFiles(paths)
	if err != nil {
		return nil, nil, nil, err
	}

	objects = make([]Object, 0, len(parsed.manifests))
	for _, manifest := range parsed.manifests {
		objects = append(objects, manifest.object())
	}

	return objects, parsed.problems, duplicateIssues(parsed.manifests), nil
}

// ParseManifestSet parses every readable identity and reports duplicate
// objects as rendered validation issues instead of aborting the scan.
func ParseManifestSet(paths []string) ([]Object, ManifestError, error) {
	objects, problems, duplicates, err := ParseManifestSetDetailed(paths)
	if err != nil {
		return objects, duplicates, err
	}

	if len(problems) != 0 {
		return objects, duplicates, problems
	}

	return objects, duplicates, nil
}

func renderIssue(item sourcedObject, message string) string {
	object := manifestDisplayID(item.object)
	if object == "" {
		return item.path + ": " + message
	}

	return formatIssue(item.path, object, message)
}

func formatIssue(path, object, message string) string {
	switch {
	case object == "":
		return message
	case path == "":
		return object + ": " + message
	default:
		return path + ": " + object + ": " + message
	}
}

type manifestReference struct {
	source        sourcedObject
	from          string
	location      string
	kind, name    string
	apiVersion    string
	hasAPIVersion bool
}

// CheckReferences rejects unresolved CAPI template references found in the
// supplied object set. It is a partial offline check, not admission validation.
func CheckReferences(paths []string) error {
	parsed, err := parseManifestSetFiles(paths)
	if err != nil {
		return err
	}

	issues := append(ManifestError{}, parsed.problems...)
	references := collectManifestReferences(parsed.manifests)
	issues = append(issues, danglingReferenceIssues(parsed.manifests, references)...)
	issues = append(issues, apiVersionIssues(parsed.manifests, references)...)

	if len(issues) != 0 {
		return issues
	}

	return nil
}

func collectManifestReferences(objects []manifestDocument) []manifestReference {
	var references []manifestReference

	for _, item := range objects {
		switch item.kind() {
		case kindClusterClass:
			references = appendClusterClassReferences(item, references)
		case kindHypervisorControlPlaneTemplate:
			references = appendControlPlaneReference(item, references)
		}
	}

	return references
}

func appendClusterClassReferences(
	item manifestDocument,
	references []manifestReference,
) []manifestReference {
	for _, location := range []string{
		"spec.infrastructure",
		"spec.controlPlane",
	} {
		references = appendSectionReference(item, references, location, "templateRef")
	}

	if item.lookup("spec.controlPlane.machineInfrastructure") != nil {
		references = appendSectionReference(
			item,
			references,
			"spec.controlPlane.machineInfrastructure",
			"templateRef",
		)
	}

	deployments, _ := item.lookup("spec.workers.machineDeployments").([]any)
	for index := range deployments {
		for _, field := range []string{"bootstrap", "infrastructure"} {
			location := fmt.Sprintf("spec.workers.machineDeployments[%d].%s", index, field)
			references = appendSectionReference(item, references, location, "templateRef")
		}
	}

	return references
}

func appendSectionReference(
	item manifestDocument,
	references []manifestReference,
	location, field string,
) []manifestReference {
	section, ok := item.lookup(location).(map[string]any)
	if !ok {
		return references
	}

	reference, ok := section[field].(map[string]any)
	if !ok {
		return references
	}

	entry, ok := newManifestReference(item, location+"."+field, reference, item.displayID())
	if !ok {
		return references
	}

	if apiVersion, ok := reference["apiVersion"].(string); ok {
		entry.apiVersion = apiVersion
		entry.hasAPIVersion = true
	}

	return append(references, entry)
}

func newManifestReference(
	item manifestDocument,
	location string,
	reference map[string]any,
	from string,
) (manifestReference, bool) {
	kind, hasKind := reference[fieldKind].(string)
	if !hasKind {
		return manifestReference{}, false
	}

	name, hasName := reference[nameKey].(string)
	if !hasName {
		return manifestReference{}, false
	}

	return manifestReference{
		source:   sourcedObject{object: item.value, path: item.path},
		from:     from,
		location: location,
		kind:     kind,
		name:     name,
	}, true
}

func appendControlPlaneReference(
	item manifestDocument,
	references []manifestReference,
) []manifestReference {
	location := "spec.template.spec.machineTemplate.spec.infrastructureRef"

	reference, ok := item.lookup(location).(map[string]any)
	if !ok {
		return references
	}

	entry, ok := newManifestReference(item, location, reference, item.name())
	if !ok {
		return references
	}

	entry.apiVersion, entry.hasAPIVersion = controlPlaneAPIVersion(reference)

	return append(references, entry)
}

func controlPlaneAPIVersion(reference map[string]any) (string, bool) {
	if apiVersion, exists := reference["apiVersion"]; exists {
		value, ok := apiVersion.(string)
		return value, ok
	}

	if apiGroup, ok := reference["apiGroup"].(string); ok {
		return apiGroup + "/", true
	}

	return "", false
}

func danglingReferenceIssues(
	manifests []manifestDocument,
	references []manifestReference,
) ManifestError {
	known := map[string]bool{}
	for _, manifest := range manifests {
		known[manifest.kind()+"\x00"+manifest.name()] = true
	}

	var issues ManifestError

	for _, reference := range references {
		if known[reference.kind+"\x00"+reference.name] {
			continue
		}

		rendered := fmt.Sprintf(
			"%s references %s %q, which is not defined in this manifest set",
			reference.location,
			reference.kind,
			reference.name,
		)

		if source := findReferencedSource(manifests, reference.from); source != nil {
			issues = append(issues, formatIssue(source.path, source.displayID(), rendered))
		} else {
			issues = append(issues, formatIssue("", reference.from, rendered))
		}
	}

	return issues
}

func findReferencedSource(manifests []manifestDocument, from string) *manifestDocument {
	for index := range manifests {
		if manifests[index].name() == from || manifests[index].displayID() == from {
			return &manifests[index]
		}
	}

	return nil
}

func apiVersionIssues(
	manifests []manifestDocument,
	references []manifestReference,
) ManifestError {
	var issues ManifestError

	for _, manifest := range manifests {
		for _, reference := range references {
			if reference.from != manifest.name() {
				continue
			}

			if message := referenceAPIVersionIssue(reference); message != "" {
				issues = append(issues, formatIssue(manifest.path, manifest.displayID(), message))
			}
		}
	}

	return issues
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

func duplicateIssues(manifests []manifestDocument) ManifestError {
	var issues ManifestError

	seen := map[string]int{}

	for _, manifest := range manifests {
		namespace, _ := manifest.namespace()
		key := manifest.kind() + "\x00" + namespace + "\x00" + manifest.name()
		seen[key]++

		if seen[key] > 1 {
			message := fmt.Sprintf(
				"%s %s is declared more than once in this manifest set; a duplicate apply would reown an object another document owns",
				manifest.kind(),
				manifest.name(),
			)
			issues = append(issues, formatIssue(manifest.path, manifest.displayID(), message))
		}
	}

	return issues
}

func lookupPath(value any, path string) any {
	result, _ := lookupPathValue(value, path)
	return result
}

func lookupPathValue(value any, path string) (any, bool) {
	current := value

	for _, segment := range strings.Split(path, ".") {
		key, index, hasIndex := strings.Cut(segment, "[")

		mapping, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}

		current, ok = mapping[key]
		if !ok {
			return nil, false
		}

		if !hasIndex {
			continue
		}

		items, ok := current.([]any)
		if !ok {
			return nil, false
		}

		number, err := strconv.Atoi(strings.TrimSuffix(index, "]"))
		if err != nil || number < 0 || number >= len(items) {
			return nil, false
		}

		current = items[number]
	}

	return current, true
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
