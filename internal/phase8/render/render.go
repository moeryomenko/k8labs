// Package render validates and renders Phase 8 workload cells without cluster access.
package render

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var fields = map[string]*regexp.Regexp{
	"CELL":                regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`),
	"MIX":                 regexp.MustCompile(`^(read-heavy|write-heavy|balanced|cpu-heavy)$`),
	"CPU_ITERATIONS":      regexp.MustCompile(`^[1-9][0-9]{2,7}$`),
	"POSTGRES_POOL_SIZE":  regexp.MustCompile(`^[1-9][0-9]?$`),
	"REDIS_POOL_SIZE":     regexp.MustCompile(`^[1-9][0-9]?$`),
	"TRACE_SAMPLE_RATIO":  regexp.MustCompile(`^(0(\.\d+)?|1(\.0+)?)$`),
	"CPU_REQUEST":         regexp.MustCompile(`^[1-9][0-9]{1,4}m$`),
	"CPU_LIMIT":           regexp.MustCompile(`^[1-9][0-9]{1,4}m$`),
	"SIDECAR_CPU_REQUEST": regexp.MustCompile(`^[1-9][0-9]{1,4}m$`),
	"SIDECAR_CPU_LIMIT":   regexp.MustCompile(`^[1-9][0-9]{1,4}m$`),
}
var placeholder = regexp.MustCompile(`\{\{([A-Z_]+)\}\}`)
var quantity = regexp.MustCompile(`^[1-9][0-9]*$`)

// Millicores accepts canonical whole-core or millicore quantities, with overflow checks.
func Millicores(value string) (int64, error) {
	milli := strings.HasSuffix(value, "m")
	digits := strings.TrimSuffix(value, "m")
	if !quantity.MatchString(digits) {
		return 0, fmt.Errorf("unsupported CPU quantity %q", value)
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || (!milli && n > math.MaxInt64/1000) {
		return 0, fmt.Errorf("unsupported CPU quantity %q", value)
	}
	if !milli {
		n *= 1000
	}
	return n, nil
}

// Render requires every declared value and rejects unexpected values or template placeholders.
func Render(template []byte, values map[string]string) ([]byte, error) {
	if len(template) == 0 || len(template) > 1<<20 {
		return nil, errors.New("invalid template size")
	}
	var unknown, missing []string
	for key := range values {
		if fields[key] == nil {
			unknown = append(unknown, key)
		}
	}
	for key := range fields {
		if _, ok := values[key]; !ok {
			missing = append(missing, key)
		}
	}
	sort.Strings(unknown)
	sort.Strings(missing)
	if len(unknown) != 0 {
		return nil, fmt.Errorf("unknown placeholder(s): %s", strings.Join(unknown, ", "))
	}
	if len(missing) != 0 {
		return nil, fmt.Errorf("missing placeholder(s): %s", strings.Join(missing, ", "))
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !fields[key].MatchString(values[key]) {
			return nil, fmt.Errorf("placeholder %s has invalid value %q", key, values[key])
		}
	}
	for _, pair := range [][2]string{{"CPU_REQUEST", "CPU_LIMIT"}, {"SIDECAR_CPU_REQUEST", "SIDECAR_CPU_LIMIT"}} {
		request, err := Millicores(values[pair[0]])
		if err != nil {
			return nil, err
		}
		limit, err := Millicores(values[pair[1]])
		if err != nil {
			return nil, err
		}
		if request > limit {
			return nil, fmt.Errorf("%s exceeds %s", pair[0], pair[1])
		}
	}
	var bad string
	output := placeholder.ReplaceAllStringFunc(string(template), func(match string) string {
		key := placeholder.FindStringSubmatch(match)[1]
		value, ok := values[key]
		if !ok {
			bad = key
			return match
		}
		return value
	})
	if bad != "" || strings.Contains(output, "{{") || strings.Contains(output, "}}") {
		return nil, fmt.Errorf("unsubstituted placeholder %q", bad)
	}
	return []byte(output), nil
}
