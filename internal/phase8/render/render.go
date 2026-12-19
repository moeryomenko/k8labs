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

var (
	cellPattern        = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)
	mixPattern         = regexp.MustCompile(`^(read-heavy|write-heavy|balanced|cpu-heavy)$`)
	iterationsPattern  = regexp.MustCompile(`^[1-9]\d{2,7}$`)
	poolSizePattern    = regexp.MustCompile(`^[1-9]\d?$`)
	sampleRatioPattern = regexp.MustCompile(`^(0(\.\d+)?|1(\.0+)?)$`)
	millicoresPattern  = regexp.MustCompile(`^[1-9]\d{1,4}m$`)
	placeholder        = regexp.MustCompile(`\{\{([A-Z_]+)\}\}`)
	quantity           = regexp.MustCompile(`^[1-9]\d*$`)
)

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
	fields := map[string]*regexp.Regexp{
		"CELL": cellPattern, "MIX": mixPattern, "CPU_ITERATIONS": iterationsPattern,
		"POSTGRES_POOL_SIZE": poolSizePattern, "REDIS_POOL_SIZE": poolSizePattern,
		"TRACE_SAMPLE_RATIO": sampleRatioPattern,
		"CPU_REQUEST":        millicoresPattern, "CPU_LIMIT": millicoresPattern,
		"SIDECAR_CPU_REQUEST": millicoresPattern, "SIDECAR_CPU_LIMIT": millicoresPattern,
	}

	if len(template) == 0 || len(template) > 1<<20 {
		return nil, errors.New("invalid template size")
	}

	if err := validateTemplateValues(values, fields); err != nil {
		return nil, err
	}

	return renderWorkloadTemplate(template, values)
}

func validateTemplateValues(values map[string]string, fields map[string]*regexp.Regexp) error {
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
		return fmt.Errorf("unknown placeholder(s): %s", strings.Join(unknown, ", "))
	}

	if len(missing) != 0 {
		return fmt.Errorf("missing placeholder(s): %s", strings.Join(missing, ", "))
	}

	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}

	sort.Strings(keys)

	for _, key := range keys {
		if !fields[key].MatchString(values[key]) {
			return fmt.Errorf("placeholder %s has invalid value %q", key, values[key])
		}
	}

	return nil
}

func renderWorkloadTemplate(template []byte, values map[string]string) ([]byte, error) {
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
