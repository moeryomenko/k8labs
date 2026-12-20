package compat

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/config"
)

const (
	parityHTMLText = "path<one>&two-café"
	bogusCluster   = "missing"
)

func parityCommand(stdout, stderr *bytes.Buffer) *cobra.Command {
	cmd := &cobra.Command{Use: labName}
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)

	return cmd
}

func assertJSONLiteral(t *testing.T, label, output, want string) {
	t.Helper()

	if !json.Valid([]byte(output)) {
		t.Fatalf("%s is not valid JSON: %q", label, output)
	}

	assertLiteralText(t, label, output, want)
}

func assertLiteralText(t *testing.T, label, output, want string) {
	t.Helper()

	for _, escaped := range []string{`\u003c`, `\u003e`, `\u0026`} {
		if strings.Contains(output, escaped) {
			t.Fatalf("%s escaped HTML characters as %q: %q", label, escaped, output)
		}
	}

	if !strings.Contains(output, want) {
		t.Fatalf("%s missing literal %q: %q", label, want, output)
	}
}

func TestSelectedClusterExplicitEmptyMatchesLegacyWording(t *testing.T) {
	cfg := config.Config{
		DefaultCluster: labName,
		Clusters: map[string]config.Cluster{
			"zeta":  {},
			labName: {},
			"alpha": {},
		},
	}

	newCommand := func() *cobra.Command {
		cmd := &cobra.Command{Use: labName}
		cmd.Flags().String(commandCluster, "", "")

		return cmd
	}

	cmd := newCommand()
	if name, err := selectedCluster(cmd, cfg); err != nil || name != labName {
		t.Fatalf("default selection = %q, %v", name, err)
	}

	cmd = newCommand()
	if err := cmd.Flags().Set(commandCluster, ""); err != nil {
		t.Fatal(err)
	}

	if _, err := selectedCluster(cmd, cfg); err == nil ||
		err.Error() != `validation error: unknown cluster ""; defined clusters: alpha, k8labs, zeta` {
		t.Fatalf("explicit empty error = %v", err)
	}

	cmd = newCommand()
	if err := cmd.Flags().Set(commandCluster, bogusCluster); err != nil {
		t.Fatal(err)
	}

	if _, err := selectedCluster(cmd, cfg); err == nil ||
		err.Error() != `validation error: unknown cluster "missing"; defined clusters: alpha, k8labs, zeta` {
		t.Fatalf("unknown selection error = %v", err)
	}
}

func TestCompatibilityJSONWritersPreserveLiteralCharacters(t *testing.T) {
	special := "/tmp/" + parityHTMLText + "/manifest.yaml"

	entries := []listEntry{{
		Name:              labName,
		Default:           true,
		Namespace:         "default",
		CAPIName:          labName,
		KubernetesVersion: corpusKubeVersion,
		Workers:           2,
		Manifest:          special,
	}}

	var textOut, jsonOut bytes.Buffer

	if err := writeCompatibilityList(parityCommand(&textOut, &bytes.Buffer{}), entries, tableFormat, false); err != nil {
		t.Fatal(err)
	}

	if err := writeCompatibilityList(parityCommand(&jsonOut, &bytes.Buffer{}), entries, jsonFormat, false); err != nil {
		t.Fatal(err)
	}

	assertLiteralText(t, "cluster list text", textOut.String(), special)
	assertJSONLiteral(t, "cluster list JSON", jsonOut.String(), special)

	nodes := parityHTMLText
	report := clusterStatusReport{
		Cluster:   parityHTMLText,
		Context:   "kind-" + parityHTMLText,
		State:     statusComplete,
		Facts:     statusFacts{Kind: true, API: true, CAPI: true, Workload: true, Ready: 1, Expected: 1, ReadyKnown: true},
		Snapshots: []string{},
		Nodes:     &nodes,
	}

	var statusText, statusJSON bytes.Buffer

	if err := printClusterStatusText(parityCommand(&statusText, &bytes.Buffer{}), report); err != nil {
		t.Fatal(err)
	}

	if err := encodeClusterStatusJSON(parityCommand(&statusJSON, &bytes.Buffer{}), report); err != nil {
		t.Fatal(err)
	}

	assertLiteralText(t, "cluster status text", statusText.String(), parityHTMLText)
	assertJSONLiteral(t, "cluster status JSON", statusJSON.String(), parityHTMLText)

	var dryRunJSON bytes.Buffer

	dryRunCmd := parityCommand(&dryRunJSON, &bytes.Buffer{})
	dryRunCmd.Flags().String("output", "", "")

	if err := dryRunCmd.Flags().Set("output", jsonFormat); err != nil {
		t.Fatal(err)
	}

	if err := printStatusDryRun(dryRunCmd, parityHTMLText, false); err != nil {
		t.Fatal(err)
	}

	assertJSONLiteral(t, "status dry-run JSON", dryRunJSON.String(), parityHTMLText)

	cacheReport := cacheVerifyReport{
		OK:        false,
		CacheDir:  "/tmp/" + parityHTMLText + "/cache",
		LockSHA:   "abc",
		Artifacts: 1,
		Images:    0,
		Problems:  []string{"cache directory is missing: /tmp/" + parityHTMLText + "/cache"},
	}

	var verifyJSON, verifyText, verifyStderr bytes.Buffer

	if err := writeCacheVerifyReport(parityCommand(&verifyJSON, &bytes.Buffer{}), cacheReport, jsonFormat, false); err == nil {
		t.Fatal("failed cache verify report did not return an error")
	}

	if err := writeCacheVerifyReport(parityCommand(&verifyText, &verifyStderr), cacheReport, tableFormat, false); err == nil {
		t.Fatal("failed cache verify text report did not return an error")
	}

	assertJSONLiteral(t, "cache verify JSON", verifyJSON.String(), cacheReport.Problems[0])
	assertLiteralText(t, "cache verify text", verifyStderr.String(), cacheReport.Problems[0])
}

func TestCLIJSONOutputWithSpecialPaths(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)

	baseDir := filepath.Join(dir, parityHTMLText)
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		t.Fatal(err)
	}

	data := []byte("artifact")

	lock := compatLockYAML("a", "files/a", data)
	lockPath := filepath.Join(baseDir, "lock.yaml")

	if err := os.WriteFile(lockPath, lock, 0o600); err != nil {
		t.Fatal(err)
	}

	mirror := filepath.Join(baseDir, "mirror-"+parityHTMLText)
	writeCompatFile(t, filepath.Join(mirror, "files", "a"), string(data))

	root := filepath.Join(baseDir, "isolated-"+parityHTMLText)
	configText := compatBaseConfig(t)
	configText = strings.Replace(configText, "lock_file: versions.lock.yaml", "lock_file: "+lockPath, 1)
	configPath := writeCompatConfig(t, baseDir, "config.yaml", configText)

	t.Run("cache populate JSON", func(t *testing.T) {
		stdout, _, err := executeCompatCLI(
			quietFlag,
			jsonFlag,
			configFlag,
			configPath,
			dryRunFlag,
			commandCache,
			cachePopulateCommand,
			isolatedRootFlag,
			root,
			sourceDirFlag,
			mirror,
		)
		if err != nil {
			t.Fatal(err)
		}

		assertJSONLiteral(t, "cache populate dry-run JSON", stdout, parityHTMLText)

		stdout, _, err = executeCompatCLI(
			quietFlag,
			jsonFlag,
			configFlag,
			configPath,
			commandCache,
			cachePopulateCommand,
			isolatedRootFlag,
			root,
			sourceDirFlag,
			mirror,
		)
		if err != nil {
			t.Fatal(err)
		}

		assertJSONLiteral(t, "cache populate JSON", stdout, parityHTMLText)

		stdout, _, err = executeCompatCLI(
			quietFlag,
			jsonFlag,
			configFlag,
			configPath,
			dryRunFlag,
			commandCache,
			pruneVerb,
			isolatedRootFlag,
			root,
		)
		if err != nil {
			t.Fatal(err)
		}

		if stdout != "{\"dry_run\":true,\"generations\":[]}\n" {
			t.Fatalf("cache prune JSON = %q", stdout)
		}
	})

	t.Run("cache verify JSON", func(t *testing.T) {
		missingRoot := filepath.Join(baseDir, "missing-"+parityHTMLText)
		body := compatBaseConfig(t)
		body = strings.Replace(body, "lock_file: versions.lock.yaml", "lock_file: "+lockPath, 1)
		body = strings.Replace(body, "cache_root: ~/.cache/k8labs", "cache_root: "+missingRoot, 1)

		path := writeCompatConfig(t, baseDir, "verify-config.yaml", body)

		stdout, _, err := executeCompatCLI(
			quietFlag,
			configFlag,
			path,
			commandCache,
			verifyCommand,
			outputFlagName,
			jsonFormat,
		)
		if err == nil {
			t.Fatal("missing cache verify succeeded")
		}

		assertJSONLiteral(t, "cache verify JSON", stdout, parityHTMLText)
	})

	t.Run("image JSON and text", func(t *testing.T) {
		imageDir := filepath.Join(baseDir, "images-"+parityHTMLText)
		baseImage := filepath.Join(imageDir, "base-"+parityHTMLText+".qcow2")
		firmware := filepath.Join(imageDir, "firmware-"+parityHTMLText+".fd")

		writeCompatFile(t, baseImage, "base")
		writeCompatFile(t, firmware, "firmware")

		body := compatBaseConfig(t)
		body = strings.Replace(body, "lock_file: versions.lock.yaml", "lock_file: "+lockPath, 1)
		body = strings.Replace(body, "build/k8labs-base.qcow2", baseImage, 1)
		body = strings.Replace(body, "build/CLOUDHV.fd", firmware, 1)

		path := writeCompatConfig(t, baseDir, "image-config.yaml", body)

		for _, args := range [][]string{
			{commandImage, commandList, outputFlagName, jsonFormat},
			{commandImage, commandStatus, outputFlagName, jsonFormat},
		} {
			stdout, _, err := executeCompatCLI(append([]string{quietFlag, configFlag, path}, args...)...)
			if err != nil {
				t.Fatal(err)
			}

			assertJSONLiteral(t, strings.Join(args, " ")+" JSON", stdout, parityHTMLText)
		}

		stdout, _, err := executeCompatCLI(quietFlag, configFlag, path, commandImage, commandList)
		if err != nil {
			t.Fatal(err)
		}

		assertLiteralText(t, "image list text", stdout, baseImage)
	})

	t.Run("cluster list JSON and text", func(t *testing.T) {
		manifest := filepath.Join(baseDir, "capi-"+parityHTMLText, "cluster.yaml")
		body := compatBaseConfig(t)
		body = strings.Replace(body, "lock_file: versions.lock.yaml", "lock_file: "+lockPath, 1)
		body = strings.Replace(body, "    manifest: capi/cluster.yaml", "    manifest: "+manifest, 1)

		path := writeCompatConfig(t, baseDir, "list-config.yaml", body)

		stdout, _, err := executeCompatCLI(
			quietFlag,
			configFlag,
			path,
			commandCluster,
			commandList,
			outputFlagName,
			jsonFormat,
		)
		if err != nil {
			t.Fatal(err)
		}

		assertJSONLiteral(t, "cluster list JSON", stdout, parityHTMLText)

		stdout, _, err = executeCompatCLI(quietFlag, configFlag, path, commandCluster, commandList)
		if err != nil {
			t.Fatal(err)
		}

		assertLiteralText(t, "cluster list text", stdout, manifest)
	})
}
