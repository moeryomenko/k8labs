package compat

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	edgeConfigName = "k8labs.yaml"
	pruneVerb      = "prune"
	tildeCacheRoot = "cache_root: ~/.cache/k8labs"
	relCacheRoot   = "cache_root: rel-cache"
	tildeAgentDir  = "agent_config_dir: ~/.config/k8labs/host-agent"
	relAgentDir    = "agent_config_dir: rel-agent"
	tildeSnapDir   = "snapshot_dir: ~/.local/state/k8labs/snapshots"
	relSnapDir     = "snapshot_dir: rel-snapshots"
	tildeLockDir   = "lock_dir: ~/.local/state/k8labs/locks"
	relLockDir     = "lock_dir: rel-locks"
)

func replaceAllOnce(t *testing.T, body string, replacements ...[2]string) string {
	t.Helper()

	for _, replacement := range replacements {
		if !strings.Contains(body, replacement[0]) {
			t.Fatalf("config missing %q", replacement[0])
		}

		body = strings.Replace(body, replacement[0], replacement[1], 1)
	}

	return body
}

func relativeCompatConfig(t *testing.T) string {
	t.Helper()

	return replaceAllOnce(
		t,
		compatBaseConfig(t),
		[2]string{tildeCacheRoot, relCacheRoot},
		[2]string{tildeAgentDir, relAgentDir},
		[2]string{tildeSnapDir, relSnapDir},
		[2]string{tildeLockDir, relLockDir},
	)
}

func TestClusterListAndValidatePreserveExplicitEmptyCAPIName(t *testing.T) {
	lab := tempValidationLab(t, func(body string) string {
		return strings.Replace(
			body,
			"  "+labName+":\n",
			"  "+labName+":\n    capi_name: \"\"\n",
			1,
		)
	})
	t.Chdir(lab)

	out, _, err := validateParityRun(t, quietFlag, commandCluster, commandList, outputFlagName, jsonFormat)
	if err != nil {
		t.Fatal(err)
	}

	var entries []struct {
		Name     string `json:"name"`
		CAPIName string `json:"capi_name"`
	}
	if err := json.Unmarshal([]byte(out), &entries); err != nil {
		t.Fatalf("list JSON %q: %v", out, err)
	}

	if len(entries) != 1 || entries[0].Name != labName || entries[0].CAPIName != "" {
		t.Fatalf("list entries = %+v", entries)
	}

	text, _, err := validateParityRun(t, quietFlag, commandCluster, commandList)
	if err != nil || !strings.Contains(text, "("+"default/"+")") {
		t.Fatalf("list text = %q, err = %v", text, err)
	}

	jsonOut, _, err := validateParityRun(
		t,
		quietFlag,
		commandValidate,
		outputFlagName,
		jsonFormat,
	)
	manifest := filepath.Join(lab, "capi", "cluster.yaml")
	want := fmt.Sprintf(
		"validation error: %s: Cluster %s: the configuration expects Cluster \"\" but the manifest set declares [%q]; %s: Cluster %s: Cluster name %q does not match clusters.%s (capi_name) \"\"",
		manifest,
		labName,
		labName,
		manifest,
		labName,
		labName,
		labName,
	)
	requireErrorText(t, err, want)

	report := decodeValidationJSON(t, jsonOut)

	manifests, _ := report[validateManifestsCommand].([]any)
	if len(manifests) != 1 {
		t.Fatalf("manifests = %#v", report[validateManifestsCommand])
	}

	problems, _ := manifests[0].(map[string]any)["problems"].([]any)
	if len(problems) != 2 || !strings.Contains(fmt.Sprint(problems[0]), `expects Cluster ""`) ||
		!strings.Contains(fmt.Sprint(problems[1]), `(capi_name) ""`) {
		t.Fatalf("manifest problems = %#v", problems)
	}
}

func TestCompatCommandsResolvePathsWithoutHome(t *testing.T) {
	lab := tempValidationLab(t, func(body string) string {
		for _, replacement := range [][2]string{
			{tildeCacheRoot, relCacheRoot},
			{tildeAgentDir, relAgentDir},
			{tildeSnapDir, relSnapDir},
			{tildeLockDir, relLockDir},
		} {
			body = strings.Replace(body, replacement[0], replacement[1], 1)
		}

		return body
	})
	if err := os.MkdirAll(filepath.Join(lab, "build"), 0o700); err != nil {
		t.Fatal(err)
	}

	org := relativeCompatConfig(t)
	t.Chdir(lab)
	t.Setenv("HOME", "")

	cases := []struct {
		name       string
		args       []string
		wantErrSub string
	}{
		{"cluster list", []string{commandCluster, commandList}, ""},
		{"cluster status dry", []string{commandCluster, commandStatus, dryRunFlag}, ""},
		{"snapshot verify", []string{commandSnapshot, verifyCommand}, ""},
		{"snapshot list", []string{commandSnapshot, commandList}, ""},
		{"image list", []string{commandImage, commandList}, ""},
		{"image status", []string{commandImage, commandStatus}, ""},
		{"validate", []string{commandValidate}, ""},
		{"validate manifests", []string{commandValidate, validateManifestsCommand}, ""},
		{"cache prune dry", []string{
			commandCache,
			pruneVerb,
			isolatedRootFlag,
			"rel-root",
			dryRunFlag,
		}, ""},
		{"cache verify", []string{commandCache, verifyCommand}, "cache error: cache"},
		{"cache populate dry", []string{
			commandCache,
			cachePopulateCommand,
			isolatedRootFlag,
			"rel-root",
			"--source-dir",
			"rel-mirror",
			dryRunFlag,
		}, "rel-mirror"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{quietFlag, configFlag, edgeConfigName}, tc.args...)

			_, _, err := executeCompatCLI(args...)
			if tc.wantErrSub == "" {
				if err != nil {
					t.Fatalf("error = %v", err)
				}

				return
			}

			if err == nil || !strings.Contains(err.Error(), tc.wantErrSub) ||
				strings.Contains(err.Error(), "HOME") {
				t.Fatalf("error = %v, want substring %q without HOME failure", err, tc.wantErrSub)
			}
		})
	}

	agentTilde := replaceAllOnce(
		t,
		org,
		[2]string{relAgentDir, "agent_config_dir: ~/agent"},
	)

	agentCfg := writeCompatConfig(t, lab, "agent-tilde.yaml", agentTilde)
	if _, _, err := executeCompatCLI(
		quietFlag,
		configFlag,
		agentCfg,
		commandSnapshot,
		commandList,
	); err != nil {
		t.Fatalf("snapshot list with unneeded tilde agent path failed: %v", err)
	}
}

func TestCompatCommandsFailWhenRequiredHomePathIsMissing(t *testing.T) {
	lab := tempValidationLab(t, func(body string) string {
		for _, replacement := range [][2]string{
			{tildeCacheRoot, relCacheRoot},
			{tildeAgentDir, relAgentDir},
			{tildeSnapDir, relSnapDir},
			{tildeLockDir, relLockDir},
		} {
			body = strings.Replace(body, replacement[0], replacement[1], 1)
		}

		return body
	})
	if err := os.MkdirAll(filepath.Join(lab, "build"), 0o700); err != nil {
		t.Fatal(err)
	}

	base := relativeCompatConfig(t)
	t.Chdir(lab)
	t.Setenv("HOME", "")

	cases := []struct {
		name        string
		old         string
		replacement string
		tildePath   string
		args        []string
	}{
		{
			"list manifest",
			"    manifest: capi/cluster.yaml",
			"    manifest: ~/cluster.yaml",
			"~/cluster.yaml",
			[]string{commandCluster, commandList},
		},
		{
			"status cache root",
			relCacheRoot,
			"cache_root: ~/cache",
			"~/cache",
			[]string{commandCluster, commandStatus, dryRunFlag},
		},
		{
			"snapshot verify store",
			relSnapDir,
			"snapshot_dir: ~/snapshots",
			"~/snapshots",
			[]string{commandSnapshot, verifyCommand},
		},
		{
			"snapshot list store",
			relSnapDir,
			"snapshot_dir: ~/snapshots",
			"~/snapshots",
			[]string{commandSnapshot, commandList},
		},
		{
			"image list base",
			"  base_image: build/k8labs-base.qcow2",
			"  base_image: ~/base.qcow2",
			"~/base.qcow2",
			[]string{commandImage, commandList},
		},
		{
			"image status firmware",
			"  firmware: build/CLOUDHV.fd",
			"  firmware: ~/firmware",
			"~/firmware",
			[]string{commandImage, commandStatus},
		},
		{
			"cache verify lock",
			"  lock_file: versions.lock.yaml",
			"  lock_file: ~/lock.yaml",
			"~/lock.yaml",
			[]string{commandCache, verifyCommand},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := replaceAllOnce(t, base, [2]string{tc.old, tc.replacement})
			path := writeCompatConfig(t, lab, strings.ReplaceAll(tc.name, " ", "-")+".yaml", body)
			args := append([]string{quietFlag, configFlag, path}, tc.args...)

			_, _, err := executeCompatCLI(args...)
			want := fmt.Sprintf(`validation error: cannot expand %q: HOME is not set`, tc.tildePath)
			requireErrorText(t, err, want)
		})
	}
}
