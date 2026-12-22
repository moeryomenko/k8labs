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

	if problems, ok := errors.AsType[*lockfile.ProblemsError](err); ok {
		return fmt.Errorf(
			"lock file error: invalid %s\n  - %s",
			path,
			strings.Join(problems.Problems, "\n  - "),
		)
	}

	if _, ok := errors.AsType[*lockfile.SchemaError](err); ok {
		return fmt.Errorf("lock file error: invalid %s", path)
	}

	if _, ok := errors.AsType[*lockfile.ParseError](err); ok {
		return fmt.Errorf("lock file error: failed to parse %s", path)
	}

	return fmt.Errorf("lock file error: invalid %s", path)
}
