package compat

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/config"
)

func TestClusterListJSON(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&out)
	Register(root)
	root.SetArgs(
		[]string{configFlag, filepath.Join(rootPath, "k8labs.yaml"), commandCluster, commandList, outputFlagName, jsonFormat},
	)
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"name": "k8labs"`) || !strings.Contains(out.String(), `"workers": 2`) {
		t.Fatal(out.String())
	}
}

func TestTimingJSONAndQuiet(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, quiet := range []bool{false, true} {
		var stdout, stderr bytes.Buffer
		root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
		root.SetOut(&stdout)
		root.SetErr(&stderr)
		Register(root)
		args := []string{configFlag, filepath.Join(rootPath, "k8labs.yaml"), jsonFlag}
		if quiet {
			args = append(args, quietFlag)
		}
		root.SetArgs(append(args, commandCluster, commandList))
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
		if quiet && stderr.Len() != 0 {
			t.Fatal(stderr.String())
		}
		if !quiet && !strings.Contains(stderr.String(), `"operation":"cluster list"`) {
			t.Fatal(stderr.String())
		}
	}
}

func TestCacheVerifyMissingIsReadOnly(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	original, err := os.ReadFile(filepath.Join(rootPath, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(
		string(original),
		"cache_root: ~/.cache/k8labs",
		"cache_root: "+filepath.Join(tmp, "missing"),
		1,
	)
	body = strings.Replace(
		body,
		"lock_file: versions.lock.yaml",
		"lock_file: "+filepath.Join(rootPath, "versions.lock.yaml"),
		1,
	)
	cfg := filepath.Join(tmp, "config.yaml")
	if err = os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	Register(root)
	root.SetArgs([]string{configFlag, cfg, commandCache, verifyCommand, outputFlagName, jsonFormat})
	if err = root.Execute(); err == nil {
		t.Fatal("missing generation accepted")
	}
	if !strings.Contains(stdout.String(), `"ok": false`) {
		t.Fatal(stdout.String())
	}
	if _, err = os.Stat(filepath.Join(tmp, "missing")); !os.IsNotExist(err) {
		t.Fatalf("verification created cache: %v", err)
	}
}

func TestSnapshotVerifyMissingProducesNoOutput(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	original, err := os.ReadFile(filepath.Join(rootPath, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(original), "snapshot_dir: ~/.local/state/k8labs/snapshots", "snapshot_dir: "+tmp, 1)
	cfg := filepath.Join(tmp, "config.yaml")
	if err = os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	Register(root)
	root.SetArgs([]string{configFlag, cfg, commandSnapshot, verifyCommand, "missing"})
	err = root.Execute()
	if err == nil || err.Error() != "snapshot error: snapshot missing does not exist" || stdout.Len() != 0 {
		t.Fatalf("error=%v stdout=%q", err, stdout.String())
	}
}

func TestSnapshotListEmptyDoesNotCreateStore(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	original, err := os.ReadFile(filepath.Join(rootPath, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(tmp, "missing")
	body := strings.Replace(string(original), "snapshot_dir: ~/.local/state/k8labs/snapshots", "snapshot_dir: "+store, 1)
	cfg := filepath.Join(tmp, "config.yaml")
	if err = os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	Register(root)
	root.SetArgs([]string{configFlag, cfg, commandSnapshot, commandList, outputFlagName, jsonFormat})
	if err = root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), `"snapshots": []`) {
		t.Fatal(stdout.String())
	}
	if _, err = os.Stat(store); !os.IsNotExist(err) {
		t.Fatalf("list created store: %v", err)
	}
}

func TestImageInspection(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	original, err := os.ReadFile(filepath.Join(rootPath, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(tmp, "base.qcow2")
	firmware := filepath.Join(tmp, "firmware.fd")
	body := strings.Replace(string(original), "base_image: build/k8labs-base.qcow2", "base_image: "+base, 1)
	body = strings.Replace(body, "firmware: build/CLOUDHV.fd", "firmware: "+firmware, 1)
	cfg := filepath.Join(tmp, "config.yaml")
	if err = os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(base, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ verb, want string }{{commandList, base + " (3 bytes)\n"}, {commandStatus, "base image: " + base + " (present)\nfirmware:   " + firmware + " (missing)\nbake image: localhost/k8labs-bake:dev\n"}} {
		var out bytes.Buffer
		root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
		root.SetOut(&out)
		root.SetErr(io.Discard)
		Register(root)
		root.SetArgs([]string{configFlag, cfg, quietFlag, commandImage, tc.verb})
		if err = root.Execute(); err != nil {
			t.Fatal(err)
		}
		if out.String() != tc.want {
			t.Fatalf("%s got %q want %q", tc.verb, out.String(), tc.want)
		}
	}
}

func TestStatusReadOnlyAndExplicitPlanes(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	kind := filepath.Join(tmp, fieldKind)
	if err = os.WriteFile(kind, []byte("#!/bin/sh\nprintf '%s\n' k8labs-mgmt\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("unexpected mutation %s", r.Method)
			w.WriteHeader(405)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/version":
			if _, err := io.WriteString(w, `{"major":"1","minor":"37","gitVersion":"v1.37.0"}`); err != nil {
				t.Errorf("write response: %v", err)
			}
		case strings.Contains(r.URL.Path, "customresourcedefinitions/"):
			if _, err := io.WriteString(w, `{"status":{"conditions":[{"type":"Established","status":"True"}]}}`); err != nil {
				t.Errorf("write response: %v", err)
			}
		case strings.Contains(r.URL.Path, "deployments/controller-manager"):
			if _, err := io.WriteString(w, `{"status":{"conditions":[{"type":"Available","status":"True"}]}}`); err != nil {
				t.Errorf("write response: %v", err)
			}
		case strings.Contains(r.URL.Path, "/clusters/"):
			if _, err := io.WriteString(w, `{"apiVersion":"cluster.x-k8s.io/v1beta2","kind":"Cluster","metadata":{"name":"k8labs"}}`); err != nil {
				t.Errorf("write response: %v", err)
			}
		case r.URL.Path == "/api/v1/namespaces/kube-system":
			if _, err := io.WriteString(w, `{"metadata":{"name":"kube-system","uid":"management"}}`); err != nil {
				t.Errorf("write response: %v", err)
			}
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	workloadServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("unexpected workload mutation %s", r.Method)
			w.WriteHeader(405)
			return
		}
		if r.URL.Path != "/api/v1/namespaces/kube-system" {
			t.Errorf("unbound workload observation %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, `{"metadata":{"name":"kube-system","uid":"workload"}}`); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer workloadServer.Close()
	makeConfig := func(name, contextName string, endpoint *httptest.Server) string {
		ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: endpoint.Certificate().Raw})
		encoded := base64.StdEncoding.EncodeToString(ca)
		p := filepath.Join(tmp, name)
		b := fmt.Sprintf(
			"apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: %s\n    certificate-authority-data: %s\ncontexts:\n- name: %s\n  context: {cluster: c, user: u}\ncurrent-context: %s\nusers:\n- name: u\n  user: {}\n",
			endpoint.URL,
			encoded,
			contextName,
			contextName,
		)
		if err := os.WriteFile(p, []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	mgmt := makeConfig("management", "kind-k8labs-mgmt", server)
	work := makeConfig("workload", "workload", workloadServer)
	original, err := os.ReadFile(filepath.Join(rootPath, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(original), "    kind: kind", "    kind: "+kind, 1)
	body = strings.Replace(
		body,
		"snapshot_dir: ~/.local/state/k8labs/snapshots",
		"snapshot_dir: "+filepath.Join(tmp, "state"),
		1,
	)
	cfg := filepath.Join(tmp, "config.yaml")
	if err = os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(extra ...string) (string, error) {
		var out bytes.Buffer
		root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
		root.SetOut(&out)
		root.SetErr(io.Discard)
		Register(root)
		argv := append(
			make([]string, 0, 7+len(extra)),
			configFlag,
			cfg,
			quietFlag,
			commandCluster,
			commandStatus,
			outputFlagName,
			jsonFormat,
		)
		root.SetArgs(append(argv, extra...))
		err := root.Execute()
		return out.String(), err
	}
	if _, err = run(); err == nil {
		t.Fatal("implicit management kubeconfig accepted")
	}
	if _, err = run("--management-kubeconfig", mgmt); err == nil {
		t.Fatal("implicit workload kubeconfig accepted")
	}
	same := makeConfig("same", "workload", server)
	if _, err = run("--management-kubeconfig", mgmt, "--workload-kubeconfig", same); err == nil {
		t.Fatal("same management and workload identity accepted")
	}
	out, err := run("--management-kubeconfig", mgmt, "--workload-kubeconfig", work)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"state": "workload-unverified"`) || !strings.Contains(out, `"nodes_ready_known": false`) ||
		strings.Contains(out, `"state": "complete"`) {
		t.Fatal(out)
	}
	if _, err = os.Stat(filepath.Join(tmp, "state")); !os.IsNotExist(err) {
		t.Fatalf("status wrote snapshot state: %v", err)
	}
}

func TestStatusRejectsExecutableCredentials(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config")
	data := `apiVersion: v1
kind: Config
clusters:
- name: c
  cluster: {server: "https://example.invalid", certificate-authority-data: YQ==}
contexts:
- name: test
  context: {cluster: c, user: u}
current-context: test
users:
- name: u
  user:
    exec: {apiVersion: client.authentication.k8s.io/v1, command: touch, args: ["/tmp/should-not-run"]}
`
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := explicitREST(p, ""); err == nil {
		t.Fatal("executable credential accepted")
	}
}

func TestCachePopulateDryRunDoesNotCreateRoot(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	mirror := filepath.Join(tmp, "mirror")
	if err = os.Mkdir(mirror, 0o700); err != nil {
		t.Fatal(err)
	}
	artifact := []byte("artifact")
	if err = os.WriteFile(filepath.Join(mirror, "file"), artifact, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(artifact)
	lock := filepath.Join(tmp, "lock.yaml")
	body := fmt.Sprintf(
		"schema_version: 2\nartifacts:\n  - id: a\n    cache_path: file\n    sha256: %x\n    url: https://example.invalid/a\n",
		sum,
	)
	if err = os.WriteFile(lock, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(filepath.Join(rootPath, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	configText := strings.Replace(string(original), "lock_file: versions.lock.yaml", "lock_file: "+lock, 1)
	cfg := filepath.Join(tmp, "config.yaml")
	if err = os.WriteFile(cfg, []byte(configText), 0o600); err != nil {
		t.Fatal(err)
	}
	cacheRoot := filepath.Join(tmp, commandCache)
	var out bytes.Buffer
	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&out)
	root.SetErr(io.Discard)
	Register(root)
	root.SetArgs(
		[]string{
			configFlag,
			cfg,
			quietFlag,
			dryRunFlag,
			commandCache,
			"populate",
			"--source-dir",
			mirror,
			isolatedRootFlag,
			cacheRoot,
		},
	)
	if err = root.Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(cacheRoot); !os.IsNotExist(err) {
		t.Fatalf("dry run created cache: %v", err)
	}
}

func TestValidationAcceptsSupportedManifest(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(filepath.Join(rootPath, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	cfg := filepath.Join(tmp, "config.yaml")
	body := strings.Replace(
		string(original),
		"lock_file: versions.lock.yaml",
		"lock_file: "+filepath.Join(rootPath, "versions.lock.yaml"),
		1,
	)
	if err = os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&out)
	root.SetErr(io.Discard)
	Register(root)
	root.SetArgs(
		[]string{configFlag, cfg, quietFlag, commandValidate, "manifests", filepath.Join(rootPath, "capi", "cluster.yaml")},
	)
	err = root.Execute()
	if err != nil {
		t.Fatalf("unexpected result %v", err)
	}
}

func TestValidationChecksAdditionalManifestSeparately(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(filepath.Join(rootPath, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	configFile := filepath.Join(dir, "config.yaml")
	body := strings.Replace(
		string(original),
		"lock_file: versions.lock.yaml",
		"lock_file: "+filepath.Join(rootPath, "versions.lock.yaml"),
		1,
	)
	body = strings.Replace(
		body,
		"manifest: capi/cluster.yaml",
		"manifest: "+filepath.Join(rootPath, capiLabel, "cluster.yaml"),
		1,
	)
	if err := os.WriteFile(configFile, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(dir, "extra.yaml")
	if err := os.WriteFile(extra, []byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: extra}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	Register(root)
	root.SetArgs([]string{configFlag, configFile, quietFlag, commandValidate, "--manifest", extra})
	err = root.Execute()
	if err != nil {
		t.Fatalf("independent additional manifest: %v", err)
	}
}

func TestValidationRejectsUnsupportedManifestKind(t *testing.T) {
	p := filepath.Join(t.TempDir(), "unsupported.yaml")
	if err := os.WriteFile(p, []byte("apiVersion: example/v1\nkind: Unsupported\nmetadata: {name: x}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkManifestSet([]string{p}, "", "", "", false); err == nil ||
		!strings.Contains(err.Error(), "unsupported manifest kind") {
		t.Fatalf("unsupported kind accepted: %v", err)
	}
}

func TestClusterAdoptExplicitlyUnsupported(t *testing.T) {
	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetErr(io.Discard)
	Register(root)
	root.SetArgs([]string{quietFlag, commandCluster, "adopt", "foreign"})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "not implemented") {
		t.Fatal("adoption accepted", err)
	}
}

func TestStatusDryRunNeedsNoToolsOrCredentials(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	original, err := os.ReadFile(filepath.Join(rootPath, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(original), "    kind: kind", "    kind: /nonexistent/kind", 1)
	cfg := filepath.Join(tmp, "config.yaml")
	if err = os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&out)
	root.SetErr(io.Discard)
	Register(root)
	root.SetArgs([]string{configFlag, cfg, quietFlag, dryRunFlag, commandCluster, commandStatus})
	if err = root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "observation skipped") {
		t.Fatal(out.String())
	}
}

func TestInvalidOutputRejectedBeforeExecution(t *testing.T) {
	var out, stderr bytes.Buffer
	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&out)
	root.SetErr(&stderr)
	Register(root)
	root.SetArgs([]string{commandCluster, commandList, outputFlagName, bogusInput})
	err := root.Execute()
	want := "error: invalid value 'bogus' for '--output <OUTPUT>'\n  [possible values: table, json]\n\nFor more information, try '--help'."
	if err == nil || err.Error() != want || stderr.Len() != 0 || out.Len() != 0 {
		t.Fatalf("err=%v stdout=%q stderr=%q", err, out.String(), stderr.String())
	}
}

func TestSnapshotVerifyEmptyReportsCountBeforeTiming(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	original, err := os.ReadFile(filepath.Join(rootPath, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(
		string(original),
		"snapshot_dir: ~/.local/state/k8labs/snapshots",
		"snapshot_dir: "+filepath.Join(tmp, "missing"),
		1,
	)
	cfg := filepath.Join(tmp, "config.yaml")
	if err = os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	Register(root)
	root.SetArgs([]string{configFlag, cfg, jsonFlag, commandSnapshot, verifyCommand})
	if err = root.Execute(); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"count":0`) ||
		!strings.Contains(lines[1], `"operation":"snapshot verify"`) {
		t.Fatal(stderr.String())
	}
}

func TestSnapshotVerifyRejectsExistingInvalidID(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	store := filepath.Join(tmp, "store")
	if err = os.MkdirAll(filepath.Join(store, labName, "snapshots", "proof"), 0o700); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(filepath.Join(rootPath, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(tmp, "config.yaml")
	body := strings.Replace(string(original), "snapshot_dir: ~/.local/state/k8labs/snapshots", "snapshot_dir: "+store, 1)
	if err = os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&out)
	root.SetErr(io.Discard)
	Register(root)
	root.SetArgs([]string{configFlag, cfg, quietFlag, commandSnapshot, verifyCommand, "proof"})
	err = root.Execute()
	if err == nil || !strings.Contains(err.Error(), "does not exist") || out.Len() != 0 {
		t.Fatal(err, out.String())
	}
}

func TestIsolatedCacheRejectsActiveAndAliases(t *testing.T) {
	dir := t.TempDir()
	active := filepath.Join(dir, "active")
	if err := os.Mkdir(active, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias")
	if err := os.Symlink(active, alias); err != nil {
		t.Fatal(err)
	}
	c := config.Config{Global: config.Global{CacheRoot: active}}
	for _, p := range []string{active, filepath.Join(active, "child"), dir, alias} {
		if err := rejectActiveOverlap(c, dir, dir, p); err == nil {
			t.Fatalf("active overlap accepted %s", p)
		}
	}
	if err := rejectActiveOverlap(c, dir, dir, filepath.Join(dir, "separate")); err != nil {
		t.Fatal(err)
	}
}

func TestUnknownSelectedClusterStopsBeforeObservation(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	for _, args := range [][]string{{commandCluster, commandList}, {commandCluster, commandStatus}, {commandCluster, "adopt", "foreign"}, {commandSnapshot, commandList}, {commandSnapshot, verifyCommand}, {commandImage, commandList}, {commandImage, commandStatus}, {commandCache, verifyCommand}, {commandValidate}, {commandValidate, "manifests"}} {
		t.Run(strings.Join(args, "/"), func(t *testing.T) {
			root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
			var out bytes.Buffer
			root.SetOut(&out)
			root.SetErr(&out)
			Register(root)
			root.SetArgs(
				append([]string{quietFlag, configFlag, filepath.Join(rootPath, "k8labs.yaml"), "--cluster", "missing"}, args...),
			)
			err := root.Execute()
			if err == nil ||
				!strings.Contains(err.Error(), `validation error: unknown cluster "missing"; defined clusters: k8labs`) {
				t.Fatalf("error = %v", err)
			}
			if out.Len() != 0 {
				t.Fatalf("unexpected output before selection: %q", out.String())
			}
		})
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("selection changed home: %v %v", entries, err)
	}
}

func TestSnapshotInspectionRejectsTimestampedSymlink(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	data, err := os.ReadFile(filepath.Join(rootPath, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(home, "snapshots")
	body := strings.Replace(string(data), "snapshot_dir: ~/.local/state/k8labs/snapshots", "snapshot_dir: "+store, 1)
	configPath := filepath.Join(home, "config.yaml")
	if err := os.WriteFile(configPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(store, labName, "snapshots")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	id := "2026-10-15T12-00-00Z"
	if err := os.Symlink(home, filepath.Join(dir, id)); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{commandSnapshot, commandList}, {commandSnapshot, verifyCommand}, {commandSnapshot, verifyCommand, id}} {
		root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		Register(root)
		root.SetArgs(append([]string{quietFlag, configFlag, configPath}, args...))
		err := root.Execute()
		if err == nil || !strings.Contains(err.Error(), "not a real directory") || out.Len() != 0 {
			t.Fatalf("%v: err=%v output=%q", args, err, out.String())
		}
	}
}

func TestStatusJSONPreviewReportsSkippedObservation(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{jsonFlag, dryRunFlag, commandCluster, commandStatus}, {dryRunFlag, commandCluster, commandStatus, outputFlagName, jsonFormat}, {offlineFlag, jsonFlag, dryRunFlag, commandCluster, commandStatus}} {
		root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		Register(root)
		root.SetArgs(append([]string{quietFlag, configFlag, filepath.Join(rootPath, "k8labs.yaml")}, args...))
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
		var result struct {
			Observation string `json:"observation"`
			Facts       any    `json:"facts"`
		}
		if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.Observation != "skipped" || result.Facts != nil {
			t.Fatalf("args=%v output=%q error=%v", args, out.String(), err)
		}
	}
}

type brokenWriter struct{ err error }

func (w brokenWriter) Write([]byte) (int, error) { return 0, w.err }

func TestClusterListOutputFailure(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	writeErr := errors.New("broken output")
	for _, format := range []string{tableFormat, jsonFormat} {
		t.Run(format, func(t *testing.T) {
			root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
			root.SetOut(brokenWriter{writeErr})
			root.SetErr(io.Discard)
			Register(root)
			root.SetArgs(
				[]string{configFlag, filepath.Join(rootPath, "k8labs.yaml"), commandCluster, commandList, outputFlagName, format},
			)
			if err := root.Execute(); !errors.Is(err, writeErr) {
				t.Fatalf("got %v, want output error", err)
			}
		})
	}
}
