package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

func validateConfigNode(node *yaml.Node, typ reflect.Type, path []string) error {
	node, err := resolveConfigNode(node)
	if err != nil || node == nil {
		return err
	}

	switch typ.Kind() {
	case reflect.Struct:
		return validateConfigStruct(node, typ, path)
	case reflect.Map:
		return validateConfigMap(node, typ)
	case reflect.Slice:
		return validateConfigSlice(node, typ)
	case reflect.Bool:
		return validateConfigBool(node)
	case reflect.Int, reflect.Int64, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return validateConfigInteger(node, typ)
	default:
		return nil
	}
}

func normalizeClusterMapKeys(root *yaml.Node) {
	if root == nil || root.Kind != yaml.MappingNode {
		return
	}

	for index := 0; index+1 < len(root.Content); index += 2 {
		key, value := root.Content[index], root.Content[index+1]
		if key.Kind == yaml.ScalarNode && key.Tag == yamlStringTag && key.Value == "clusters" &&
			value.Kind == yaml.MappingNode {
			normalizeClusterEntries(value)
		}
	}
}

func normalizeClusterEntries(mapping *yaml.Node) {
	last := map[string]int{}
	content := mapping.Content

	for index := 0; index+1 < len(content); index += 2 {
		key := content[index]
		if key.Kind != yaml.ScalarNode || key.Tag == yamlMergeTag {
			continue
		}

		converted := *key
		converted.Tag = yamlStringTag
		converted.Style = 0
		converted.Anchor = ""
		converted.Alias = nil
		content[index] = &converted
		last[converted.Value] = index
	}

	filtered := make([]*yaml.Node, 0, len(content))
	for index := 0; index+1 < len(content); index += 2 {
		key := content[index]
		if key.Kind == yaml.ScalarNode && key.Tag == yamlStringTag && last[key.Value] != index {
			continue
		}

		filtered = append(filtered, key, content[index+1])
	}

	mapping.Content = filtered
}

func sanitizeBuildUnknownKeys(root *yaml.Node) {
	global := findConfigMappingValue(root, legacyGlobalKey)

	build := findConfigMappingValue(global, legacyBuildKey)
	if build == nil || build.Kind != yaml.MappingNode {
		return
	}

	sanitizeBuildMapping(build)
}

func findConfigMappingValue(node *yaml.Node, keyName string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}

	for index := 0; index+1 < len(node.Content); index += 2 {
		key := node.Content[index]
		if key.Kind == yaml.ScalarNode && key.Tag == yamlStringTag && key.Value == keyName {
			return node.Content[index+1]
		}
	}

	return nil
}

func sanitizeBuildMapping(mapping *yaml.Node) {
	known := map[string]bool{
		"bake_image": true, "template_dir": true, "only": true,
		"var_file": true, legacyPrepareKey: true,
	}

	lastUnknown := map[string]int{}

	for index := 0; index+1 < len(mapping.Content); index += 2 {
		key, value := mapping.Content[index], mapping.Content[index+1]
		if key.Kind != yaml.ScalarNode || known[key.Value] {
			continue
		}

		sanitizeDuplicateKeys(value)

		lastUnknown[key.Value] = index
	}

	filtered := make([]*yaml.Node, 0, len(mapping.Content))
	for index := 0; index+1 < len(mapping.Content); index += 2 {
		key := mapping.Content[index]
		if key.Kind == yaml.ScalarNode && !known[key.Value] && lastUnknown[key.Value] != index {
			continue
		}

		filtered = append(filtered, mapping.Content[index], mapping.Content[index+1])
	}

	mapping.Content = filtered
}

func sanitizeDuplicateKeys(node *yaml.Node) {
	if node == nil {
		return
	}

	switch node.Kind {
	case yaml.MappingNode:
		last := map[string]int{}

		for index := 0; index+1 < len(node.Content); index += 2 {
			key := node.Content[index]
			sanitizeDuplicateKeys(node.Content[index+1])

			if key.Kind == yaml.ScalarNode {
				last[key.Value] = index
			}
		}

		filtered := make([]*yaml.Node, 0, len(node.Content))
		for index := 0; index+1 < len(node.Content); index += 2 {
			key := node.Content[index]
			if key.Kind == yaml.ScalarNode && last[key.Value] != index {
				continue
			}

			filtered = append(filtered, key, node.Content[index+1])
		}

		node.Content = filtered
	case yaml.SequenceNode, yaml.DocumentNode:
		for _, child := range node.Content {
			sanitizeDuplicateKeys(child)
		}
	}
}

func decodeConfigDocument(data []byte) (*yaml.Node, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))

	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		return nil, err
	}

	var extra yaml.Node
	if err := decoder.Decode(&extra); err == nil {
		return nil, fmt.Errorf("multiple configuration documents")
	} else if !errors.Is(err, io.EOF) {
		return nil, err
	}

	if document.Kind == yaml.DocumentNode && len(document.Content) != 0 {
		return document.Content[0], nil
	}

	return &yaml.Node{Kind: yaml.ScalarNode, Tag: yamlNullTag}, nil
}

func normalizeConfigDocument(root *yaml.Node) (*yaml.Node, []byte, error) {
	normalized, err := normalizeConfigNode(root, map[*yaml.Node]bool{})
	if err != nil {
		return nil, nil, err
	}

	normalizeClusterMapKeys(normalized)
	sanitizeBuildUnknownKeys(normalized)

	encoded, err := yaml.Marshal(normalized)
	if err != nil {
		return nil, nil, err
	}

	reparsed, err := decodeConfigDocument(encoded)
	if err != nil {
		return nil, nil, err
	}

	return reparsed, encoded, nil
}

func normalizeConfigNode(node *yaml.Node, stack map[*yaml.Node]bool) (*yaml.Node, error) {
	if node == nil {
		return nil, nil
	}

	if node.Kind == yaml.AliasNode {
		if node.Alias == nil {
			return nil, fmt.Errorf("invalid YAML alias")
		}

		return normalizeConfigNode(node.Alias, stack)
	}

	if stack[node] {
		return nil, fmt.Errorf("recursive YAML alias")
	}

	stack[node] = true
	defer delete(stack, node)

	copied := *node
	copied.Anchor = ""

	copied.Alias = nil
	if copied.Kind == yaml.ScalarNode && copied.Style == yaml.TaggedStyle {
		copied.Tag = ""
		copied.Style = 0
	}

	copied.Content = make([]*yaml.Node, len(node.Content))
	for index, child := range node.Content {
		normalized, err := normalizeConfigNode(child, stack)
		if err != nil {
			return nil, err
		}

		copied.Content[index] = normalized
	}

	return &copied, nil
}

func resolveYAMLNode(node *yaml.Node, stack map[*yaml.Node]bool) (*yaml.Node, error) {
	if node == nil {
		return nil, nil
	}

	if node.Kind == yaml.AliasNode {
		if node.Alias == nil {
			return nil, fmt.Errorf("invalid YAML alias")
		}

		return resolveYAMLNode(node.Alias, stack)
	}

	if stack[node] {
		return nil, fmt.Errorf("recursive YAML alias")
	}

	stack[node] = true
	defer delete(stack, node)

	resolved := *node
	resolved.Anchor = ""
	resolved.Alias = nil

	resolved.Content = make([]*yaml.Node, len(node.Content))
	for index, child := range node.Content {
		copied, err := resolveYAMLNode(child, stack)
		if err != nil {
			return nil, err
		}

		resolved.Content[index] = copied
	}

	return &resolved, nil
}

func resolveConfigNode(node *yaml.Node) (*yaml.Node, error) {
	for node != nil && (node.Kind == yaml.DocumentNode || node.Kind == yaml.AliasNode) {
		if node.Kind == yaml.DocumentNode {
			if len(node.Content) == 0 {
				return nil, nil
			}

			node = node.Content[0]

			continue
		}

		node = node.Alias
	}

	return node, nil
}

func validateConfigStruct(node *yaml.Node, typ reflect.Type, path []string) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("invalid configuration object")
	}

	for index := 0; index+1 < len(node.Content); index += 2 {
		key, value := node.Content[index], node.Content[index+1]
		if key.Tag == yamlMergeTag {
			return fmt.Errorf("unsupported merge key")
		}

		if err := validateConfigMappingKey(key); err != nil {
			return err
		}

		field, ok := configFieldByTag(typ, key.Value)
		if !ok {
			continue
		}

		if err := validateConfigNode(value, field.Type, append(path, key.Value)); err != nil {
			return err
		}
	}

	return nil
}

func validateConfigMap(node *yaml.Node, typ reflect.Type) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("invalid configuration mapping")
	}

	for index := 0; index+1 < len(node.Content); index += 2 {
		key, value := node.Content[index], node.Content[index+1]
		if key.Tag == yamlMergeTag {
			return fmt.Errorf("unsupported merge key")
		}

		if key.Kind != yaml.ScalarNode {
			return fmt.Errorf("invalid configuration mapping key")
		}

		if err := validateConfigNode(value, typ.Elem(), append([]string(nil), "*")); err != nil {
			return err
		}
	}

	return nil
}

func validateConfigSlice(node *yaml.Node, typ reflect.Type) error {
	if node.Kind != yaml.SequenceNode {
		return fmt.Errorf("invalid configuration list")
	}

	for _, item := range node.Content {
		if err := validateConfigNode(item, typ.Elem(), []string{"[]"}); err != nil {
			return err
		}
	}

	return nil
}

func validateConfigMappingKey(key *yaml.Node) error {
	if key == nil || key.Kind != yaml.ScalarNode || key.Tag != yamlStringTag {
		return fmt.Errorf("invalid configuration mapping key")
	}

	return nil
}

func validateConfigBool(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode || isQuotedYAML(node) {
		return fmt.Errorf("invalid boolean value")
	}

	switch node.Value {
	case "true", "True", "TRUE", "false", "False", "FALSE":
		return nil
	default:
		return fmt.Errorf("invalid boolean value")
	}
}

func validateConfigInteger(node *yaml.Node, typ reflect.Type) error {
	if node.Kind != yaml.ScalarNode || isQuotedYAML(node) || node.Tag != "!!int" {
		return fmt.Errorf("invalid integer value")
	}

	maximum := integerMaximum(typ)
	if _, err := parseConfigUnsigned(node.Value, maximum); err != nil {
		return fmt.Errorf("invalid integer value")
	}

	return nil
}

func isQuotedYAML(node *yaml.Node) bool {
	const quoted = yaml.DoubleQuotedStyle | yaml.SingleQuotedStyle | yaml.LiteralStyle | yaml.FoldedStyle
	return node.Style&quoted != 0
}

func integerMaximum(typ reflect.Type) uint64 {
	if typ.Kind() == reflect.Int {
		return math.MaxUint32
	}

	switch typ.Kind() {
	case reflect.Uint16:
		return math.MaxUint16
	case reflect.Uint32:
		return math.MaxUint32
	default:
		return math.MaxUint64
	}
}

func parseConfigUnsigned(raw string, maximum uint64) (uint64, error) {
	text := strings.TrimSpace(raw)
	if text == "" || text[0] == '-' {
		return 0, fmt.Errorf("invalid integer")
	}

	if text[0] == '+' {
		text = text[1:]
	}

	base, digits, err := configIntegerDigits(text)
	if err != nil {
		return 0, err
	}

	value, err := strconv.ParseUint(digits, base, 64)
	if err != nil || value > maximum {
		return 0, fmt.Errorf("invalid integer")
	}

	return value, nil
}

func configIntegerDigits(text string) (base int, digits string, err error) {
	switch {
	case strings.HasPrefix(text, "0x"):
		return 16, text[2:], checkConfigDigits(text[2:], "0123456789abcdefABCDEF")
	case strings.HasPrefix(text, "0o"):
		return 8, text[2:], checkConfigDigits(text[2:], "01234567")
	case strings.HasPrefix(text, "0b"):
		return 2, text[2:], checkConfigDigits(text[2:], "01")
	case text == "0":
		return 10, text, nil
	case text == "" || text[0] == '0':
		return 0, "", fmt.Errorf("invalid integer")
	default:
		return 10, text, checkConfigDigits(text, "0123456789")
	}
}

func checkConfigDigits(text, alphabet string) error {
	if text == "" {
		return fmt.Errorf("invalid integer")
	}

	for _, r := range text {
		if !strings.ContainsRune(alphabet, r) {
			return fmt.Errorf("invalid integer")
		}
	}

	return nil
}

func configFieldByTag(typ reflect.Type, tag string) (reflect.StructField, bool) {
	for index := range typ.NumField() {
		field := typ.Field(index)
		if strings.Split(field.Tag.Get("yaml"), ",")[0] == tag {
			return field, true
		}
	}

	return reflect.StructField{}, false
}

func applyNullConfigStrings(node *yaml.Node, value reflect.Value, path []string) error {
	node, err := resolveConfigNode(node)
	if err != nil || node == nil {
		return err
	}

	switch value.Kind() {
	case reflect.Struct:
		return applyNullStruct(node, value, path)
	case reflect.Map:
		return applyNullMap(node, value, path)
	case reflect.Slice:
		return applyNullSlice(node, value, path)
	case reflect.String:
		applyNullString(node, value, path)
	}

	return nil
}

func applyNullStruct(node *yaml.Node, value reflect.Value, path []string) error {
	if node.Kind != yaml.MappingNode {
		return nil
	}

	for index := 0; index+1 < len(node.Content); index += 2 {
		key, child := node.Content[index], node.Content[index+1]

		field, ok := configFieldByTag(value.Type(), key.Value)
		if !ok {
			continue
		}
		// Field index lookup through the tag helper is not directly exposed.
		fieldValue := value.FieldByName(field.Name)
		if err := applyNullConfigStrings(child, fieldValue, append(path, key.Value)); err != nil {
			return err
		}
	}

	return nil
}

func applyNullMap(node *yaml.Node, value reflect.Value, path []string) error {
	if node.Kind != yaml.MappingNode {
		return nil
	}

	keyType := value.Type().Key()

	for index := 0; index+1 < len(node.Content); index += 2 {
		key, child := node.Content[index], node.Content[index+1]
		mapKey := reflect.New(keyType).Elem()
		mapKey.SetString(key.Value)

		current := value.MapIndex(mapKey)
		if !current.IsValid() {
			continue
		}

		updated := reflect.New(value.Type().Elem()).Elem()
		updated.Set(current)

		if err := applyNullConfigStrings(child, updated, append(path, "*")); err != nil {
			return err
		}

		value.SetMapIndex(mapKey, updated)
	}

	return nil
}

func applyNullSlice(node *yaml.Node, value reflect.Value, path []string) error {
	if node.Kind != yaml.SequenceNode {
		return nil
	}

	for index := 0; index < len(node.Content) && index < value.Len(); index++ {
		if err := applyNullConfigStrings(node.Content[index], value.Index(index), append(path, "[]")); err != nil {
			return err
		}
	}

	return nil
}

func applyNullString(node *yaml.Node, value reflect.Value, path []string) {
	if node.Kind != yaml.ScalarNode || node.Tag != yamlNullTag {
		return
	}

	if isOptionalConfigPath(path) {
		if len(path) == 3 && path[0] == legacyGlobalKey && path[1] == legacyBuildKey && path[2] == legacyPrepareKey {
			value.SetString("")
		}

		return
	}

	value.SetString(node.Value)
}

func isOptionalConfigPath(path []string) bool {
	if len(path) == 0 {
		return false
	}

	switch path[0] {
	case "default_cluster":
		return len(path) == 1
	case "management":
		return len(path) == 2 && path[1] == "cache_root"
	case legacyGlobalKey:
		return len(path) == 3 && path[1] == legacyBuildKey && path[2] == legacyPrepareKey
	case "clusters":
		return isOptionalClusterPath(path)
	default:
		return false
	}
}

func isOptionalClusterPath(path []string) bool {
	if len(path) < 3 || path[1] != "*" {
		return false
	}

	if len(path) == 3 {
		return path[2] == "capi_name" || path[2] == "kubeconfig"
	}

	return len(path) == 4 && path[2] == "network" && path[3] == "wan_interface"
}
