package operational

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	legacyBOMProblem          = "document 2: did not find expected <document start> at line 2 column 1"
	legacyValidateCmd         = "validate"
	legacyAddonsDirFlag       = "--addons-dir"
	legacyManifestFlag        = "--manifest"
	legacyAddonsDirEqualsFlag = "--addons-dir="
)

func TestLegacyCLIValidateRejectsUTF8BOMManifest(t *testing.T) {
	lab := newLegacyLab(t)
	manifest := filepath.Join(lab.dir, "bom.yaml")

	source := "\ufeffapiVersion: v1\nkind: ConfigMap\nmetadata: {name: x}\n"
	if err := os.WriteFile(manifest, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}

	result := runLegacyCLI(
		t,
		lab,
		lab.dir,
		legacyConfigFlag,
		lab.config,
		legacyQuietFlag,
		legacyValidateCmd,
		"manifests",
		manifest,
	)

	wantProblem := manifest + ": " + legacyBOMProblem

	if result.code != 1 {
		t.Fatalf("BOM manifest exit %d, want 1; stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
	}

	for _, want := range []string{"Manifests invalid: k8labs", "0 object(s) checked", wantProblem} {
		if !strings.Contains(result.stdout, want) {
			t.Errorf("BOM stdout missing %q:\n%s", want, result.stdout)
		}
	}

	if !strings.Contains(result.stderr, wantProblem) || strings.Contains(result.stderr, "panicked") {
		t.Fatalf("BOM stderr=%q", result.stderr)
	}
}

func TestLegacyCLIValidateRejectsEmptyPathFlags(t *testing.T) {
	lab := newLegacyLab(t)

	flagError := func(flag string) string {
		return "error: a value is required for '--" + flag + " <PATH>' but none was supplied\n\nFor more information, try '--help'.\n"
	}
	cases := []struct {
		name string
		args []string
		want string
	}{
		{
			"validate addons dir empty",
			[]string{legacyQuietFlag, legacyValidateCmd, legacyAddonsDirFlag, ""},
			flagError("addons-dir"),
		},
		{
			"validate manifest empty",
			[]string{legacyQuietFlag, legacyValidateCmd, legacyManifestFlag, ""},
			flagError("manifest"),
		},
		{
			"validate manifests addons dir empty",
			[]string{legacyQuietFlag, legacyValidateCmd, "manifests", legacyAddonsDirFlag, "", "missing.yaml"},
			flagError("addons-dir"),
		},
		{
			"validate manifests addons dir equals empty",
			[]string{legacyQuietFlag, legacyValidateCmd, "manifests", legacyAddonsDirEqualsFlag, "missing.yaml"},
			flagError("addons-dir"),
		},
		{
			"validate addons dir missing value",
			[]string{legacyQuietFlag, legacyValidateCmd, legacyAddonsDirFlag},
			flagError("addons-dir"),
		},
		{
			"validate manifest missing value",
			[]string{legacyQuietFlag, legacyValidateCmd, legacyManifestFlag},
			flagError("manifest"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := runLegacyCLI(t, lab, lab.dir, tc.args...)
			if result.code != 2 {
				t.Fatalf("exit %d, want 2; stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
			}

			if result.stdout != "" {
				t.Fatalf("stdout = %q, want empty", result.stdout)
			}

			if result.stderr != tc.want {
				t.Fatalf("stderr = %q, want %q", result.stderr, tc.want)
			}
		})
	}
}
