package compat

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

func validateLockBytes(path string, raw []byte) error {
	if !utf8.Valid(raw) {
		return fmt.Errorf("lock file error: failed to read %s", path)
	}

	err := lockfile.Validate(raw)
	if err == nil {
		return nil
	}

	var problems *lockfile.ProblemsError
	if errors.As(err, &problems) {
		return fmt.Errorf(
			"lock file error: invalid %s\n  - %s",
			path,
			strings.Join(problems.Problems, "\n  - "),
		)
	}

	var schema *lockfile.SchemaError
	if errors.As(err, &schema) {
		return fmt.Errorf("lock file error: invalid %s", path)
	}

	var parse *lockfile.ParseError
	if errors.As(err, &parse) {
		return fmt.Errorf("lock file error: failed to parse %s", path)
	}

	return fmt.Errorf("lock file error: invalid %s", path)
}
