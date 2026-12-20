package hostcli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestRPCDryRunDoesNotReadConfiguration(t *testing.T) {
	p := &fakeProbes{}

	out, err := execute(
		t,
		p,
		dryRunFlag,
		"--config",
		filepath.Join(t.TempDir(), "absent"),
		clusterFlagName,
		"missing",
		commandAgent,
		healthCommand,
		"--rpc",
	)
	if err != nil || !strings.Contains(out, "no observations") || p.calls != 0 {
		t.Fatalf("out=%q calls=%d err=%v", out, p.calls, err)
	}
}

func TestRPCRejectsUnexpectedSettingsBeforeCredentials(t *testing.T) {
	dir := t.TempDir()

	root := filepath.Join(dir, commandAgent)
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}

	original, err := os.ReadFile("../../k8labs.yaml")
	if err != nil {
		t.Fatal(err)
	}

	cfg := filepath.Join(dir, "k8labs.yaml")

	contents := strings.Replace(
		string(original),
		"agent_config_dir: ~/.config/k8labs/host-agent",
		"agent_config_dir: "+root,
		1,
	)
	if err = os.WriteFile(cfg, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, raw := range []string{`{"agent_address":"localhost","server_name":"hypervisor-agent","manager_identity":"spiffe://k8labs/provider/manager"}`, `{"agent_address":"127.0.0.1","server_name":"wrong","manager_identity":"spiffe://k8labs/provider/manager"}`, `{"agent_address":"127.0.0.1","server_name":"hypervisor-agent","manager_identity":"wrong"}`} {
		if err = os.WriteFile(filepath.Join(root, "settings.json"), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err = (systemProbes{}).AgentRPC(context.Background(), Options{ConfigPath: cfg}); err == nil {
			t.Fatalf("accepted settings %s", raw)
		}
	}
}

func TestRPCInputRejectsSymlinksAndExposedKey(t *testing.T) {
	root := t.TempDir()

	dir, err := openHealthDir(root)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = dir.Close() }()

	keyPath := filepath.Join(root, "manager.key")
	if err = os.WriteFile(keyPath, []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err = os.Chmod(keyPath, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err = readHealthFile(dir, "manager.key", true); err == nil {
		t.Fatal("accepted exposed key")
	}

	if err = os.Chmod(keyPath, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err = readHealthFile(dir, "manager.key", true); err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(t.TempDir(), "link")
	if err = os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}

	if _, err = openHealthDir(link); err == nil {
		t.Fatal("accepted linked root")
	}

	if err = os.Symlink(root, filepath.Join(root, "tls")); err != nil {
		t.Fatal(err)
	}

	if _, err = openHealthDir(filepath.Join(root, "tls")); err == nil {
		t.Fatal("accepted linked tls directory")
	}

	if err = os.Symlink("manager.key", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	if _, err = readHealthFile(dir, "link", true); err == nil {
		t.Fatal("accepted linked key")
	}
}

type failedAgentProbe struct{ fakeProbes }

func (p *failedAgentProbe) Agent(context.Context, Options) (AgentReport, error) {
	return AgentReport{}, errors.New("agent error: HostAgent settings are missing")
}

func TestLocalHealthProbeErrorProducesNoOutput(t *testing.T) {
	out, err := execute(t, &failedAgentProbe{}, commandAgent, healthCommand)
	if err == nil || err.Error() != "agent error: HostAgent settings are missing" || out != "" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestRPCOfflineRejectsBeforeProbe(t *testing.T) {
	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().Bool("offline", false, "")
	root.PersistentFlags().Bool("dry-run", false, "")

	p := &fakeProbes{}
	RegisterWith(root, p)
	root.SetArgs([]string{"--offline", commandAgent, healthCommand, "--rpc"})

	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "offline mode") || p.calls != 0 {
		t.Fatalf("offline probe: calls=%d err=%v", p.calls, err)
	}
}
