package lockfile

import (
	"errors"
	"strings"
	"testing"
)

const (
	releaseValueLine = `release: "44"`
	kindParse        = "parse"
	kindSchema       = "schema"
)

func TestValidateClassifiesExplicitTaggedScalars(t *testing.T) {
	tests := []struct {
		name     string
		old      string
		repl     string
		wantKind string
	}{
		{name: "bool with number", old: releaseValueLine, repl: "release: !!bool 5", wantKind: kindParse},
		{name: "bool with yes", old: releaseValueLine, repl: "release: !!bool yes", wantKind: kindParse},
		{name: "int text", old: releaseValueLine, repl: "release: !!int xx", wantKind: kindParse},
		{name: "float text", old: releaseValueLine, repl: "release: !!float v1", wantKind: kindParse},
		{name: "null text", old: releaseValueLine, repl: "release: !!null x", wantKind: kindParse},
		{name: "explicit null quoted empty", old: releaseValueLine, repl: `release: !!null ""`, wantKind: kindParse},
		{name: "bool true", old: releaseValueLine, repl: "release: !!bool true", wantKind: kindSchema},
		{name: "int value", old: releaseValueLine, repl: "release: !!int 44", wantKind: kindSchema},
		{name: "quoted int value", old: releaseValueLine, repl: `release: !!int "44"`, wantKind: kindSchema},
		{name: "custom tag number", old: releaseValueLine, repl: "release: !foo 5", wantKind: kindSchema},
		{name: "custom tag string", old: releaseValueLine, repl: "release: !foo bar"},
		{name: "custom tag quoted number", old: releaseValueLine, repl: `release: !foo "5"`},
		{name: "string value", old: releaseValueLine, repl: "release: !!str 5"},
		{name: "timestamp value", old: releaseValueLine, repl: "release: !!timestamp 2020-01-01"},
		{name: "binary value", old: releaseValueLine, repl: "release: !!binary abc"},
		{name: "schema_version string", old: "schema_version: 2", repl: "schema_version: !!str 2", wantKind: kindSchema},
		{name: "schema_version int", old: "schema_version: 2", repl: "schema_version: !!int 2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Replace(operationalMinimalLock, tc.old, tc.repl, 1)
			if raw == operationalMinimalLock {
				t.Fatal("mutation did not apply")
			}

			err := Validate([]byte(raw))
			assertLockErrorKind(t, err, tc.wantKind)
		})
	}
}

func assertLockErrorKind(t *testing.T, err error, wantKind string) {
	t.Helper()

	if wantKind == "" {
		if err != nil {
			t.Fatalf("Validate error = %v", err)
		}

		return
	}

	if err == nil {
		t.Fatalf("Validate accepted input, want %s error", wantKind)
	}

	var (
		parse  *ParseError
		schema *SchemaError
	)

	switch wantKind {
	case kindParse:
		if !errors.As(err, &parse) {
			t.Fatalf("error %T (%v), want ParseError", err, err)
		}
	case kindSchema:
		if !errors.As(err, &schema) {
			t.Fatalf("error %T (%v), want SchemaError", err, err)
		}
	default:
		t.Fatalf("unknown wantKind %q", wantKind)
	}
}

func TestValidateClassifiesSemanticProblems(t *testing.T) {
	raw := strings.Replace(
		operationalMinimalLock,
		"schema_version: 2",
		"schema_version: 1",
		1,
	)

	err := Validate([]byte(raw))

	var problems *ProblemsError
	if !errors.As(err, &problems) {
		t.Fatalf("error %T (%v), want ProblemsError", err, err)
	}

	if len(problems.Problems) != 1 || !strings.Contains(problems.Problems[0], "schema_version 1") {
		t.Fatalf("problems = %v", problems.Problems)
	}
}
