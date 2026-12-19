package lockfile

import "strings"

// ParseError reports a lock document that is not valid YAML or cannot be
// converted into a YAML value.
type ParseError struct {
	Err error
}

func (e *ParseError) Error() string {
	return e.Err.Error()
}

func (e *ParseError) Unwrap() error {
	return e.Err
}

// SchemaError reports a parsed lock document whose field shapes do not match
// the lock schema.
type SchemaError struct {
	Err error
}

func (e *SchemaError) Error() string {
	return e.Err.Error()
}

func (e *SchemaError) Unwrap() error {
	return e.Err
}

// ProblemsError reports semantic lock invariant violations.
type ProblemsError struct {
	Problems []string
}

func (e *ProblemsError) Error() string {
	return strings.Join(e.Problems, "\n  - ")
}
