package lockfile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

func canonicalYAML(raw []byte) ([]byte, error) {
	if bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
		return nil, fmt.Errorf("invalid UTF-8 byte order mark")
	}

	if !utf8.Valid(raw) {
		return nil, fmt.Errorf("invalid UTF-8")
	}

	document, err := decodeSingleYAMLDocument(raw)
	if err != nil {
		return nil, err
	}

	value, err := convertYAMLNode(document, map[*yaml.Node]bool{})
	if err != nil {
		return nil, err
	}

	var rendered strings.Builder
	if err := writeCanonicalValue(&rendered, value); err != nil {
		return nil, err
	}

	rendered.WriteByte('\n')

	return []byte(rendered.String()), nil
}

func decodeSingleYAMLDocument(raw []byte) (*yaml.Node, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(raw))

	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		if errors.Is(err, io.EOF) {
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: yamlNullTag}, nil
		}

		return nil, err
	}

	var extra yaml.Node
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, fmt.Errorf("multiple YAML documents")
		}

		return nil, err
	}

	if document.Kind == yaml.DocumentNode && len(document.Content) != 0 {
		return document.Content[0], nil
	}

	return &yaml.Node{Kind: yaml.ScalarNode, Tag: yamlNullTag}, nil
}

func convertYAMLNode(node *yaml.Node, stack map[*yaml.Node]bool) (any, error) {
	if node == nil {
		return nil, nil
	}

	if stack[node] {
		return nil, fmt.Errorf("recursive YAML alias")
	}

	stack[node] = true
	defer delete(stack, node)

	switch node.Kind {
	case yaml.DocumentNode:
		if len(node.Content) == 0 {
			return nil, nil
		}

		return convertYAMLNode(node.Content[0], stack)
	case yaml.AliasNode:
		if node.Alias == nil {
			return nil, fmt.Errorf("invalid YAML alias")
		}

		return convertYAMLNode(node.Alias, stack)
	case yaml.ScalarNode:
		return convertYAMLScalar(node)
	case yaml.SequenceNode:
		return convertYAMLSequence(node, stack)
	case yaml.MappingNode:
		return convertYAMLMapping(node, stack)
	default:
		return nil, fmt.Errorf("unsupported YAML node")
	}
}

func convertYAMLSequence(node *yaml.Node, stack map[*yaml.Node]bool) ([]any, error) {
	items := make([]any, 0, len(node.Content))
	for _, child := range node.Content {
		value, err := convertYAMLNode(child, stack)
		if err != nil {
			return nil, err
		}

		items = append(items, value)
	}

	return items, nil
}

func convertYAMLMapping(node *yaml.Node, stack map[*yaml.Node]bool) (map[string]any, error) {
	result := make(map[string]any, len(node.Content)/2)
	seen := map[string]bool{}

	for index := 0; index+1 < len(node.Content); index += 2 {
		keyNode, valueNode := node.Content[index], node.Content[index+1]

		keyValue, err := convertYAMLNode(keyNode, stack)
		if err != nil {
			return nil, err
		}

		identity, err := canonicalMappingIdentity(keyValue)
		if err != nil {
			return nil, err
		}

		if seen[identity] {
			return nil, fmt.Errorf("duplicate YAML mapping key")
		}

		seen[identity] = true

		key, err := canonicalMappingKey(keyNode, keyValue)
		if err != nil {
			return nil, err
		}

		value, err := convertYAMLNode(valueNode, stack)
		if err != nil {
			return nil, err
		}

		result[key] = value
	}

	return result, nil
}

func canonicalMappingIdentity(value any) (string, error) {
	var rendered strings.Builder
	if err := writeCanonicalValue(&rendered, value); err != nil {
		return "", err
	}

	return rendered.String(), nil
}

func canonicalMappingKey(node *yaml.Node, value any) (string, error) {
	resolved := resolveKeyNode(node)
	if resolved == nil {
		return yamlNullText, nil
	}

	if isCustomYAMLTag(resolved) || isComplexKeyValue(value) {
		return renderYAMLKey(resolved)
	}

	switch key := value.(type) {
	case string:
		return key, nil
	case nil:
		return yamlNullText, nil
	case bool:
		return strconv.FormatBool(key), nil
	case int64:
		return strconv.FormatInt(key, 10), nil
	case uint64:
		return strconv.FormatUint(key, 10), nil
	case float64:
		return formatCanonicalFloat(key), nil
	default:
		return renderYAMLKey(resolved)
	}
}

func resolveKeyNode(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.AliasNode {
		node = node.Alias
	}

	return node
}

func isComplexKeyValue(value any) bool {
	switch value.(type) {
	case []any, map[string]any:
		return true
	default:
		return false
	}
}

func renderYAMLKey(node *yaml.Node) (string, error) {
	cleaned := cleanYAMLKeyNode(node, map[*yaml.Node]bool{})

	rendered, err := yaml.Marshal(cleaned)
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(string(rendered)), nil
}

func cleanYAMLKeyNode(node *yaml.Node, stack map[*yaml.Node]bool) *yaml.Node {
	if node == nil {
		return nil
	}

	if node.Kind == yaml.AliasNode {
		if node.Alias == nil || stack[node] {
			return nil
		}

		stack[node] = true
		defer delete(stack, node)

		return cleanYAMLKeyNode(node.Alias, stack)
	}

	copied := *node
	copied.Anchor = ""
	copied.Alias = nil
	copied.Style = 0

	copied.Content = make([]*yaml.Node, len(node.Content))
	for index, child := range node.Content {
		copied.Content[index] = cleanYAMLKeyNode(child, stack)
	}

	return &copied
}

func convertYAMLScalar(node *yaml.Node) (any, error) {
	switch node.Tag {
	case yamlNullTag:
		return convertYAMLNull(node)
	case "!!bool":
		return convertYAMLBoolScalar(node)
	case "!!int":
		return convertYAMLIntScalar(node)
	case "!!float":
		return convertYAMLScalarFloat(node)
	case yamlMergeTag:
		return "<<", nil
	default:
		return convertYAMLScalarDefault(node)
	}
}

func convertYAMLNull(node *yaml.Node) (any, error) {
	if explicitYAMLTag(node) && !isExplicitYAMLNull(node.Value) {
		return nil, invalidTaggedScalar(node)
	}

	return nil, nil
}

func isExplicitYAMLNull(value string) bool {
	switch value {
	case "~", yamlNullText, "Null", "NULL":
		return true
	default:
		return false
	}
}

func isYAMLNull(value string) bool {
	return value == "" || isExplicitYAMLNull(value)
}

func convertYAMLBoolScalar(node *yaml.Node) (any, error) {
	value, ok := parseYAMLBool(node.Value)
	if ok {
		return value, nil
	}

	if explicitYAMLTag(node) {
		return nil, invalidTaggedScalar(node)
	}

	return node.Value, nil
}

func parseYAMLBool(value string) (parsed, ok bool) {
	switch value {
	case "true", "True", "TRUE":
		return true, true
	case "false", "False", "FALSE":
		return false, true
	default:
		return false, false
	}
}

func convertYAMLIntScalar(node *yaml.Node) (any, error) {
	value, matched, err := parseCanonicalInteger(node.Value)
	if err != nil {
		return nil, err
	}

	if matched {
		return value, nil
	}

	if explicitYAMLTag(node) {
		return nil, invalidTaggedScalar(node)
	}

	return node.Value, nil
}

func convertYAMLScalarFloat(node *yaml.Node) (any, error) {
	if node.Style == 0 {
		if value, matched, err := parseCanonicalInteger(node.Value); matched || err != nil {
			return value, err
		}
	}

	value, ok := parseCanonicalFloat(node.Value)
	if !ok {
		if explicitYAMLTag(node) {
			return nil, invalidTaggedScalar(node)
		}

		return node.Value, nil
	}

	return canonicalFloatValue(value), nil
}

func convertYAMLScalarDefault(node *yaml.Node) (any, error) {
	if node.Style == 0 {
		if value, matched, err := parseCanonicalInteger(node.Value); matched || err != nil {
			return value, err
		}
	}

	if isCustomYAMLTag(node) {
		return convertCustomTaggedScalar(node)
	}

	return node.Value, nil
}

func isCustomYAMLTag(node *yaml.Node) bool {
	return strings.HasPrefix(node.Tag, "!") && !strings.HasPrefix(node.Tag, "!!")
}

func convertCustomTaggedScalar(node *yaml.Node) (any, error) {
	if hasYAMLQuotedStyle(node) {
		return node.Value, nil
	}

	return convertImplicitScalar(node.Value)
}

func convertImplicitScalar(raw string) (any, error) {
	if isYAMLNull(raw) {
		return nil, nil
	}

	if value, ok := parseYAMLBool(raw); ok {
		return value, nil
	}

	if value, matched, err := parseCanonicalInteger(raw); matched || err != nil {
		return value, err
	}

	if value, ok := parseCanonicalFloat(raw); ok {
		return canonicalFloatValue(value), nil
	}

	return raw, nil
}

func canonicalFloatValue(value float64) any {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return nil
	}

	return value
}

func hasYAMLQuotedStyle(node *yaml.Node) bool {
	const quoted = yaml.DoubleQuotedStyle | yaml.SingleQuotedStyle | yaml.LiteralStyle | yaml.FoldedStyle
	return node.Style&quoted != 0
}

func explicitYAMLTag(node *yaml.Node) bool {
	return node.Style&yaml.TaggedStyle != 0
}

func invalidTaggedScalar(node *yaml.Node) error {
	return fmt.Errorf("invalid %s scalar %q", node.Tag, node.Value)
}

func parseCanonicalInteger(raw string) (value any, matched bool, err error) {
	if raw == "" || strings.ContainsRune(raw, '_') {
		return nil, false, nil
	}

	negative := false

	text := raw
	if text[0] == '+' || text[0] == '-' {
		negative = text[0] == '-'
		text = text[1:]
	}

	base, digits, ok := canonicalIntegerDigits(text)
	if !ok {
		return nil, false, nil
	}

	value, ok = parseCanonicalMagnitude(negative, digits, base)
	if !ok {
		return nil, false, fmt.Errorf("integer out of range: %s", raw)
	}

	return value, true, nil
}

func parseCanonicalMagnitude(negative bool, digits string, base int) (any, bool) {
	if negative {
		value, err := strconv.ParseInt("-"+digits, base, 64)
		if err != nil {
			return nil, false
		}

		return value, true
	}

	if value, err := strconv.ParseInt(digits, base, 64); err == nil {
		return value, true
	}

	magnitude, err := strconv.ParseUint(digits, base, 64)
	if err != nil {
		return nil, false
	}

	return magnitude, true
}

func canonicalIntegerDigits(text string) (base int, digits string, ok bool) {
	switch {
	case strings.HasPrefix(text, "0x"):
		digits, ok := validateCanonicalDigits(text[2:], "0123456789abcdefABCDEF")
		return 16, digits, ok
	case strings.HasPrefix(text, "0o"):
		digits, ok := validateCanonicalDigits(text[2:], "01234567")
		return 8, digits, ok
	case strings.HasPrefix(text, "0b"):
		digits, ok := validateCanonicalDigits(text[2:], "01")
		return 2, digits, ok
	case text == "0":
		return 10, text, true
	case text == "" || text[0] == '0':
		return 0, "", false
	default:
		digits, ok := validateCanonicalDigits(text, "0123456789")
		return 10, digits, ok
	}
}

func validateCanonicalDigits(text, alphabet string) (string, bool) {
	if text == "" {
		return "", false
	}

	for _, character := range text {
		if !strings.ContainsRune(alphabet, character) {
			return "", false
		}
	}

	return text, true
}

func parseCanonicalFloat(raw string) (float64, bool) {
	if raw == "" || strings.ContainsRune(raw, '_') {
		return 0, false
	}

	text := raw
	sign := 1.0

	if text[0] == '+' || text[0] == '-' {
		if text[0] == '-' {
			sign = -1
		}

		text = text[1:]
	}

	switch strings.ToLower(text) {
	case ".inf":
		return math.Inf(int(sign)), true
	case ".nan":
		return math.NaN(), true
	}

	if !validCanonicalFloatText(text) {
		return 0, false
	}

	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, false
	}

	return value, true
}

func validCanonicalFloatText(text string) bool {
	mantissa, exponent, hasExponent := strings.Cut(strings.ToLower(text), "e")
	if hasExponent && !validCanonicalExponent(exponent) {
		return false
	}

	return validCanonicalMantissa(mantissa)
}

func validCanonicalExponent(exponent string) bool {
	if exponent == "" {
		return false
	}

	if exponent[0] == '+' || exponent[0] == '-' {
		exponent = exponent[1:]
	}

	return exponent != "" && digitsOnly(exponent)
}

func validCanonicalMantissa(mantissa string) bool {
	if strings.Count(mantissa, ".") > 1 {
		return false
	}

	whole, fraction, hasFraction := strings.Cut(mantissa, ".")
	if whole == "" {
		return hasFraction && fraction != "" && digitsOnly(fraction)
	}

	if !digitsOnly(whole) || (len(whole) > 1 && whole[0] == '0') {
		return false
	}

	return !hasFraction || fraction == "" || digitsOnly(fraction)
}

func digitsOnly(text string) bool {
	for _, character := range text {
		if character < '0' || character > '9' {
			return false
		}
	}

	return true
}

func formatCanonicalFloat(value float64) string {
	exponent := strconv.FormatFloat(value, 'e', -1, 64)
	expIndex := strings.LastIndexByte(exponent, 'e')

	exp, err := strconv.Atoi(exponent[expIndex+1:])
	if err != nil {
		return exponent
	}

	if exp >= -5 && exp < 16 {
		text := strconv.FormatFloat(value, 'f', -1, 64)
		if !strings.ContainsRune(text, '.') {
			text += ".0"
		}

		return text
	}

	return normalizeExponent(exponent)
}

func normalizeExponent(text string) string {
	index := strings.LastIndexByte(text, 'e')
	if index < 0 {
		return text
	}

	mantissa, exponent := text[:index], text[index+1:]

	sign := ""
	if exponent != "" && (exponent[0] == '+' || exponent[0] == '-') {
		sign = exponent[:1]
		exponent = exponent[1:]
	}

	exponent = strings.TrimLeft(exponent, "0")
	if exponent == "" {
		exponent = "0"
	}

	return mantissa + "e" + sign + exponent
}

func writeCanonicalValue(builder *strings.Builder, value any) error {
	switch item := value.(type) {
	case nil:
		builder.WriteString(yamlNullText)
	case bool:
		builder.WriteString(strconv.FormatBool(item))
	case string:
		writeCanonicalString(builder, item)
	case int64:
		builder.WriteString(strconv.FormatInt(item, 10))
	case uint64:
		builder.WriteString(strconv.FormatUint(item, 10))
	case float64:
		builder.WriteString(formatCanonicalFloat(item))
	case []any:
		return writeCanonicalSequence(builder, item)
	case map[string]any:
		return writeCanonicalMapping(builder, item)
	default:
		return fmt.Errorf("unsupported canonical value")
	}

	return nil
}

func writeCanonicalSequence(builder *strings.Builder, items []any) error {
	builder.WriteByte('[')

	for index, item := range items {
		if index != 0 {
			builder.WriteByte(',')
		}

		if err := writeCanonicalValue(builder, item); err != nil {
			return err
		}
	}

	builder.WriteByte(']')

	return nil
}

func writeCanonicalMapping(builder *strings.Builder, mapping map[string]any) error {
	keys := make([]string, 0, len(mapping))
	for key := range mapping {
		keys = append(keys, key)
	}

	sort.Strings(keys)
	builder.WriteByte('{')

	for index, key := range keys {
		if index != 0 {
			builder.WriteByte(',')
		}

		writeCanonicalString(builder, key)
		builder.WriteByte(':')

		if err := writeCanonicalValue(builder, mapping[key]); err != nil {
			return err
		}
	}

	builder.WriteByte('}')

	return nil
}

func writeCanonicalString(builder *strings.Builder, value string) {
	builder.WriteByte('"')

	for _, character := range value {
		switch character {
		case '"':
			builder.WriteString(`\"`)
		case '\\':
			builder.WriteString(`\\`)
		case '\b':
			builder.WriteString(`\b`)
		case '\f':
			builder.WriteString(`\f`)
		case '\n':
			builder.WriteString(`\n`)
		case '\r':
			builder.WriteString(`\r`)
		case '\t':
			builder.WriteString(`\t`)
		default:
			if character < 0x20 {
				_, _ = fmt.Fprintf(builder, `\u%04x`, character)
			} else {
				builder.WriteRune(character)
			}
		}
	}

	builder.WriteByte('"')
}
