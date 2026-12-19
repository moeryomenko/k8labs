package fixture

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

// processProfileTransport is a test-only process supervisor. The operation key
// and CAS are local test state, not a qualified live scheduler transport.
type processProfileTransport struct {
	owner                                   ownership.Identity
	binary, kubeconfig, directory, endpoint string
	cmd                                     *exec.Cmd
	operation, version                      string
	count                                   int
	client                                  *http.Client
}

func (p *processProfileTransport) Observe(ctx context.Context) (ProfileState, error) {
	if p.cmd == nil || p.cmd.Process == nil {
		return ProfileState{}, errors.New("scheduler not running")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.endpoint+"/configz", http.NoBody)
	if err != nil {
		return ProfileState{}, err
	}

	response, err := p.client.Do(req)
	if err != nil {
		return ProfileState{}, err
	}

	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		return ProfileState{}, fmt.Errorf("scheduler configz status %d", response.StatusCode)
	}

	var body map[string]any
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&body); err != nil {
		return ProfileState{}, err
	}

	component, ok := body["componentconfig"].(map[string]any)
	if !ok {
		return ProfileState{}, errors.New("missing componentconfig")
	}

	profiles, ok := component["profiles"].([]any)
	if !ok || len(profiles) != 1 {
		return ProfileState{}, errors.New("unexpected scheduler profiles")
	}

	profile, ok := profiles[0].(map[string]any)
	if !ok {
		return ProfileState{}, errors.New("invalid scheduler profile")
	}

	name, ok := profile["schedulerName"].(string)
	if !ok || name == "" {
		return ProfileState{}, errors.New("missing effective scheduler profile")
	}

	return ProfileState{
		Owner:        p.owner,
		Version:      p.version,
		Profile:      name,
		OperationKey: p.operation,
		Instance:     fmt.Sprintf("pid-%d", p.cmd.Process.Pid),
	}, nil
}

func (p *processProfileTransport) start(ctx context.Context, profile, operation string) error {
	if p.cmd != nil {
		_ = p.cmd.Process.Kill()
		_ = p.cmd.Wait()
		p.cmd = nil
	}

	profileFile := "least-allocated.yaml"
	if profile == wrongSchedulerLabel || profile == "desired-scheduler" {
		profileFile = "most-allocated.yaml"
	}

	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "research", "kube-sched", "profiles", profileFile))
	if err != nil {
		return err
	}

	var config map[string]any
	if err := yaml.Unmarshal(raw, &config); err != nil {
		return err
	}

	profiles, ok := config["profiles"].([]any)
	if !ok || len(profiles) != 1 {
		return errors.New("bad checked-in profile")
	}

	profiles[0].(map[string]any)["schedulerName"] = profile
	config["clientConnection"] = map[string]any{"kubeconfig": p.kubeconfig}
	config["leaderElection"] = map[string]any{"leaderElect": false}

	configBytes, err := yaml.Marshal(config)
	if err != nil {
		return err
	}

	p.count++

	path := filepath.Join(p.directory, fmt.Sprintf("scheduler-%d.yaml", p.count))
	if err := os.WriteFile(path, configBytes, 0o600); err != nil {
		return err
	}

	port := strings.TrimPrefix(p.endpoint, "https://127.0.0.1:")
	cmd := exec.Command(
		p.binary,
		"--config="+path,
		"--bind-address=127.0.0.1",
		"--secure-port="+port,
		"--authorization-always-allow-paths=/configz,/healthz,/readyz,/livez",
	)

	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		return err
	}

	p.cmd, p.operation, p.version = cmd, operation, fmt.Sprintf("version-%d", p.count)
	for {
		read, e := p.Observe(ctx)
		if e == nil && read.Profile == profile {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("scheduler configz unavailable: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (p *processProfileTransport) Set(ctx context.Context, expected ProfileState, target, key string) error {
	actual, err := p.Observe(ctx)
	if err != nil {
		return err
	}

	if actual != expected {
		return errors.New("stale local process state")
	}

	if target == "desired-scheduler" {
		target = wrongSchedulerLabel
	}

	return p.start(ctx, target, key)
}
func (p *processProfileTransport) Fence(context.Context) error { return nil }

func TestP09IsolatedSchedulerWrongProfileRestored(t *testing.T) {
	if os.Getenv("K8LABS_ISOLATED_SCHEDULER_TEST") != "1" {
		t.Skip("opt-in isolated qualification")
	}

	interfaces, err := net.Interfaces()
	if err != nil || len(interfaces) != 2 {
		t.Fatal("isolated network required")
	}

	names := map[string]bool{}
	for _, i := range interfaces {
		names[i.Name] = true
	}

	if !names["lo"] || !names["isolated0"] {
		t.Fatal("isolated network required")
	}

	uidMap, err := os.ReadFile("/proc/self/uid_map")
	if err != nil || strings.Contains(string(uidMap), "4294967295") {
		t.Fatal("isolated user namespace required")
	}

	assets, binary, output := os.Getenv(
		"K8LABS_ENVTEST_ASSETS",
	), os.Getenv(
		"K8LABS_SCHEDULER_BINARY",
	), os.Getenv(
		"K8LABS_QUALIFICATION_OUT",
	)
	if !filepath.IsAbs(assets) || !filepath.IsAbs(binary) || !filepath.IsAbs(output) {
		t.Fatal("absolute assets, scheduler and evidence paths required")
	}

	existing := false

	environment := &envtest.Environment{
		BinaryAssetsDirectory:    assets,
		UseExistingCluster:       &existing,
		ControlPlaneStartTimeout: 45 * time.Second,
		ControlPlaneStopTimeout:  15 * time.Second,
	}

	cfg, err := environment.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := environment.Stop(); e != nil {
			t.Error(e)
		}
	}()

	dir := t.TempDir()
	kube := clientcmdapi.NewConfig()
	kube.Clusters[modeIsolated] = &clientcmdapi.Cluster{Server: cfg.Host, CertificateAuthorityData: cfg.CAData}
	kube.AuthInfos[modeIsolated] = &clientcmdapi.AuthInfo{
		ClientCertificateData: cfg.CertData,
		ClientKeyData:         cfg.KeyData,
		Token:                 cfg.BearerToken,
		Username:              cfg.Username,
		Password:              cfg.Password,
	}
	kube.Contexts[modeIsolated] = &clientcmdapi.Context{Cluster: modeIsolated, AuthInfo: modeIsolated}
	kube.CurrentContext = modeIsolated

	kubeBytes, err := clientcmd.Write(*kube)
	if err != nil {
		t.Fatal(err)
	}

	kubePath := filepath.Join(dir, "kubeconfig")
	if err = os.WriteFile(kubePath, kubeBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	address := listener.Addr().String()
	_ = listener.Close()
	owner := ownership.Identity{
		Installation: modeIsolated,
		Network:      "test",
		ClusterUID:   "test-cluster",
		OwnerUID:     "test-owner",
		Generation:   1,
	}

	transport := &processProfileTransport{
		owner:      owner,
		binary:     binary,
		kubeconfig: kubePath,
		directory:  dir,
		endpoint:   "https://" + address,
		client: &http.Client{
			Timeout:   time.Second,
			Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		},
	}
	defer func() {
		if transport.cmd != nil {
			_ = transport.cmd.Process.Kill()
			_ = transport.cmd.Wait()
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	if err = transport.start(ctx, "baseline-scheduler", ""); err != nil {
		t.Fatal(err)
	}

	baseline, err := transport.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}

	store := ownership.Store{Path: filepath.Join(dir, "journal.json")}

	fixture := ProfileFixture{Transport: transport, Expected: owner}
	if err = fixture.Prepare(ctx, store, "profile-change", "desired-scheduler"); err == nil {
		t.Fatal("wrong effective profile accepted")
	}

	wrong, err := transport.Observe(ctx)
	if err != nil || wrong.Profile != wrongSchedulerLabel || wrong.Instance == baseline.Instance {
		t.Fatalf("wrong profile not witnessed: %+v %v", wrong, err)
	}

	if err = store.Recover(ctx, fixture); err != nil {
		t.Fatal(err)
	}

	restored, err := transport.Observe(ctx)
	if err != nil || restored.Profile != baseline.Profile || restored.Instance == wrong.Instance {
		t.Fatalf("baseline not restored: %+v %v", restored, err)
	}

	records, dirty, err := store.Read()
	if err != nil || dirty || len(records) != 1 || records[0].Cleanup != "verified" {
		t.Fatalf("journal not clean: %v %v", records, err)
	}

	if err = os.MkdirAll(output, 0o700); err != nil {
		t.Fatal(err)
	}

	outDir, err := os.MkdirTemp(output, "profile-")
	if err != nil {
		t.Fatal(err)
	}

	data, err := json.MarshalIndent(
		map[string]any{
			baselineLabel:   baseline,
			"wrong":         wrong,
			"restored":      restored,
			"cleanup":       records[0].Cleanup,
			"burst_started": false,
			"provenance":    "isolated envtest with real kube-scheduler configz; operation identity is test transport only",
		},
		"",
		"  ",
	)
	if err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(filepath.Join(outDir, "profile.json"), append(data, 10), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Logf("evidence: %s", outDir)
}
