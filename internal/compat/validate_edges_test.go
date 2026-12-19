package compat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	bomManifestProblem       = "document 2: did not find expected <document start> at line 2 column 1"
	bomConfigMapSource       = "\ufeffapiVersion: v1\nkind: ConfigMap\nmetadata: {name: x}\n"
	validationAddonsDirFlag  = "--addons-dir"
	validationManifestFlag   = "--manifest"
	validationManifestEquals = "--manifest="
	validationAddonsDirEq    = "--addons-dir="
)

func TestValidateManifestsRejectsUTF8BOM(t *testing.T) {
	lab := tempValidationLab(t, nil)
	t.Chdir(lab)

	manifest := filepath.Join(lab, "bom.yaml")

	if err := os.WriteFile(manifest, []byte(bomConfigMapSource), 0o600); err != nil {
		t.Fatal(err)
	}

	out, _, err := validateParityRun(t, quietFlag, commandValidate, validateManifestsCommand, manifest)
	wantProblem := manifest + ": " + bomManifestProblem

	if err == nil || err.Error() != "validation error: k8labs:\n  - "+wantProblem {
		t.Fatalf("error = %v", err)
	}

	for _, want := range []string{"Manifests invalid: k8labs", "0 object(s) checked", wantProblem} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout %q does not contain %q", out, want)
		}
	}

	jsonOut, _, err := validateParityRun(
		t,
		quietFlag,
		commandValidate,
		validateManifestsCommand,
		manifest,
		outputFlagName,
		jsonFormat,
	)
	if err == nil {
		t.Fatal("BOM manifest accepted in JSON mode")
	}

	report := decodeValidationJSON(t, jsonOut)
	if report["objects"] != float64(0) || report["ok"] != false {
		t.Fatalf("report = %#v", report)
	}

	problems, _ := report["problems"].([]any)
	if len(problems) != 1 || problems[0] != wantProblem {
		t.Fatalf("problems = %#v", report["problems"])
	}

	if strings.Contains(jsonOut, `\u003c`) {
		t.Fatalf("JSON escaped HTML in diagnostic: %s", jsonOut)
	}
}

func TestValidateRejectsConfiguredManifestUTF8BOM(t *testing.T) {
	lab := tempValidationLab(t, func(body string) string {
		return strings.Replace(body, "manifest: capi/cluster.yaml", "manifest: capi/bom.yaml", 1)
	})
	t.Chdir(lab)

	manifest := filepath.Join(lab, "capi", "bom.yaml")

	if err := os.WriteFile(manifest, []byte(bomConfigMapSource), 0o600); err != nil {
		t.Fatal(err)
	}

	out, _, err := validateParityRun(t, quietFlag, commandValidate)

	wantProblem := manifest + ": " + bomManifestProblem

	if err == nil || err.Error() != "validation error: "+wantProblem {
		t.Fatalf("error = %v", err)
	}

	for _, want := range []string{"Configuration valid:", "Manifests invalid: k8labs", "0 object(s) checked", wantProblem} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout %q does not contain %q", out, want)
		}
	}
}

func TestValidateRejectsUTF8BOMOverrideManifest(t *testing.T) {
	lab := tempValidationLab(t, nil)
	t.Chdir(lab)

	manifest := filepath.Join(lab, "bom-override.yaml")

	if err := os.WriteFile(manifest, []byte(bomConfigMapSource), 0o600); err != nil {
		t.Fatal(err)
	}

	out, _, err := validateParityRun(
		t,
		quietFlag,
		commandValidate,
		validationManifestFlag,
		manifest,
	)

	wantProblem := manifest + ": " + bomManifestProblem
	if err == nil || err.Error() != "validation error: "+wantProblem {
		t.Fatalf("error = %v", err)
	}

	for _, want := range []string{"Configuration valid:", "Manifests valid: k8labs", "Manifests invalid: --manifest", wantProblem} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout %q does not contain %q", out, want)
		}
	}
}

func TestValidateRejectsEmptyPathFlagsBeforeExecution(t *testing.T) {
	lab := tempValidationLab(t, nil)
	t.Chdir(lab)

	flagError := func(flag string) string {
		return "error: a value is required for '--" + flag + " <PATH>' but none was supplied\n\nFor more information, try '--help'."
	}
	cases := []struct {
		name string
		args []string
		want string
	}{
		{
			"addons dir empty",
			[]string{quietFlag, commandValidate, validationAddonsDirFlag, ""},
			flagError(addonsDirFlag),
		},
		{
			"addons dir equals empty",
			[]string{quietFlag, commandValidate, validationAddonsDirEq},
			flagError(addonsDirFlag),
		},
		{
			"manifests addons dir empty",
			[]string{quietFlag, commandValidate, validateManifestsCommand, validationAddonsDirFlag, "", "missing.yaml"},
			flagError(addonsDirFlag),
		},
		{
			"manifests addons dir equals empty",
			[]string{quietFlag, commandValidate, validateManifestsCommand, validationAddonsDirEq, "missing.yaml"},
			flagError(addonsDirFlag),
		},
		{
			"manifest empty",
			[]string{quietFlag, commandValidate, validationManifestFlag, ""},
			flagError(manifestFlag),
		},
		{
			"manifest equals empty",
			[]string{quietFlag, commandValidate, validationManifestEquals},
			flagError(manifestFlag),
		},
		{
			"addons dir missing value",
			[]string{quietFlag, commandValidate, validationAddonsDirFlag},
			flagError(addonsDirFlag),
		},
		{
			"manifest missing value",
			[]string{quietFlag, commandValidate, validationManifestFlag},
			flagError(manifestFlag),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, stderr, err := validateParityRun(t, tc.args...)
			requireErrorText(t, err, tc.want)

			if out != "" || stderr != "" {
				t.Fatalf("stdout=%q stderr=%q, want no execution output", out, stderr)
			}
		})
	}
}
