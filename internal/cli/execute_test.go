package cli

import (
	"bytes"
	"strings"
	"testing"
)

const (
	quietTestFlag    = "--quiet"
	verboseTestFlag  = "--verbose"
	validateTestVerb = "validate"
)

func TestExecuteNoArgumentsIsUsageErrorOnStderr(t *testing.T) {
	var out, errs bytes.Buffer

	err := Execute(t.Context(), New(&out, &errs), nil)
	if ExitCode(err) != 2 {
		t.Fatalf("exit code = %d, want 2; err = %v", ExitCode(err), err)
	}

	if out.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", out.String())
	}

	if !strings.Contains(errs.String(), "Usage:") {
		t.Fatalf("stderr = %q, want usage", errs.String())
	}
}

func TestExecuteExplicitHelpSucceeds(t *testing.T) {
	var out, errs bytes.Buffer

	if err := Execute(t.Context(), New(&out, &errs), []string{"--help"}); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), "Usage:") || errs.Len() != 0 {
		t.Fatalf("stdout = %q, stderr = %q", out.String(), errs.String())
	}
}

func TestExecuteQuietVerboseConflictIsUsageError(t *testing.T) {
	for _, argv := range [][]string{
		{quietTestFlag, verboseTestFlag, validateTestVerb},
		{validateTestVerb, quietTestFlag, verboseTestFlag},
		{"-v", quietTestFlag, "cluster", "list"},
	} {
		var out, errs bytes.Buffer

		err := Execute(t.Context(), New(&out, &errs), argv)
		if ExitCode(err) != 2 || err == nil ||
			!strings.Contains(err.Error(), "--quiet") ||
			!strings.Contains(err.Error(), "--verbose") {
			t.Errorf("%v: err = %v, exit code = %d", argv, err, ExitCode(err))
		}

		if out.Len() != 0 || errs.Len() != 0 {
			t.Errorf("%v: stdout = %q, stderr = %q", argv, out.String(), errs.String())
		}
	}
}
