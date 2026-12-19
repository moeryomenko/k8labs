//go:build linux

package hostcli

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/execx"
)

func TestSystemProbesUseReadOnlyInputs(t *testing.T) {
	dir := t.TempDir()

	root := filepath.Join(dir, commandAgent)
	if err := os.MkdirAll(filepath.Join(root, "tls"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(root, "state"), 0o700); err != nil {
		t.Fatal(err)
	}

	sockets := filepath.Join(dir, "sockets")
	if err := os.Mkdir(sockets, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"ca.crt", "server.crt", "server.key"} {
		if err := os.WriteFile(filepath.Join(root, "tls", name), []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	settings := fmt.Sprintf(
		`{"agent_address":"10.0.0.1","server_name":"agent","manager_identity":"manager","unit":"/unit","tls_dir":"/tls","ssh_public_key":"/key","socket_root":%q}`,
		sockets,
	)
	if err := os.WriteFile(filepath.Join(root, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}

	stateDir := filepath.Join(root, "state")
	for _, folder := range []string{"images", "firmware"} {
		if err := os.Mkdir(filepath.Join(stateDir, folder), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	image := filepath.Join(stateDir, "images", "test.qcow2")
	firmware := filepath.Join(stateDir, "firmware", "CLOUDHV.fd")

	payload := []byte("fixture")
	for _, path := range []string{image, firmware} {
		if err := os.WriteFile(path, payload, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	digest := sha256.Sum256(payload)

	manifest := fmt.Sprintf(
		`{"images":{"/host-state/images/test.qcow2":{"path":%q,"sha256":"%x"}},"firmware":{"path":%q,"sha256":"%x"}}`,
		image,
		digest,
		firmware,
		digest,
	)
	if err := os.WriteFile(filepath.Join(root, "state", "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}

	source, err := os.ReadFile("../../k8labs.yaml")
	if err != nil {
		t.Fatal(err)
	}

	text := strings.Replace(string(source), "agent_config_dir: ~/.config/k8labs/host-agent", "agent_config_dir: "+root, 1)

	cfg := filepath.Join(dir, "k8labs.yaml")
	if err = os.WriteFile(cfg, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	sysroot := filepath.Join(dir, "sys")
	if err = os.MkdirAll(filepath.Join(sysroot, "k8sbr0", "brif", "veth0"), 0o700); err != nil {
		t.Fatal(err)
	}

	runtime := filepath.Join(dir, "run")
	if err = os.MkdirAll(filepath.Join(runtime, "k8snet"), 0o700); err != nil {
		t.Fatal(err)
	}

	listener, err := net.Listen("unix", filepath.Join(runtime, "k8snet", "control.sock"))
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = listener.Close() }()

	calls := []string{}
	p := systemProbes{
		SysClassNet: sysroot,
		RuntimeRoot: runtime,
		LookPath:    func(name string) (string, error) { return "/fake/" + name, nil },
		Run: func(_ context.Context, path string, args ...string) (execx.Result, error) {
			calls = append(calls, filepath.Base(path)+" "+strings.Join(args, " "))
			switch filepath.Base(path) {
			case "systemctl":
				return execx.Result{Stdout: []byte("LoadState=loaded\nActiveState=active\nSubState=running\n")}, nil
			case "nft":
				return execx.Result{}, nil
			case "journalctl":
				return execx.Result{Stdout: []byte("logs\n")}, nil
			default:
				t.Fatalf("unexpected command %s %v", path, args)
				return execx.Result{}, nil
			}
		},
	}
	opt := Options{ConfigPath: cfg}

	a, err := p.Agent(context.Background(), opt)
	if err != nil || !a.Healthy {
		t.Fatalf("agent=%+v err=%v", a, err)
	}

	if err = os.WriteFile(image, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}

	bad, err := p.Agent(context.Background(), opt)
	if err != nil || bad.Manifest || bad.Healthy {
		t.Fatalf("tampered staging accepted: %+v %v", bad, err)
	}

	n, err := p.Network(context.Background(), opt)
	if err != nil || !n.Healthy || len(n.Attached) != 1 || n.Attached[0] != "veth0" {
		t.Fatalf("network=%+v err=%v", n, err)
	}

	logs, err := p.Logs(context.Background(), opt, 12)
	if err != nil || string(logs) != "logs\n" {
		t.Fatalf("logs=%q err=%v", logs, err)
	}

	for _, call := range calls {
		if strings.Contains(call, " start ") || strings.Contains(call, " stop ") || strings.Contains(call, " add ") ||
			strings.Contains(call, " delete ") {
			t.Fatalf("mutating command %q", call)
		}
	}
}

func TestMissingSettingsHasLegacyAgentPrefix(t *testing.T) {
	dir := t.TempDir()

	source, err := os.ReadFile("../../k8labs.yaml")
	if err != nil {
		t.Fatal(err)
	}

	root := filepath.Join(dir, "absent")
	text := strings.Replace(string(source), "agent_config_dir: ~/.config/k8labs/host-agent", "agent_config_dir: "+root, 1)

	cfg := filepath.Join(dir, "k8labs.yaml")
	if err = os.WriteFile(cfg, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err = (systemProbes{}).Agent(context.Background(), Options{ConfigPath: cfg})

	want := "agent error: HostAgent settings are missing: " + filepath.Join(
		root,
		"settings.json",
	) + "; run `k8labs agent install` first"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v want %s", err, want)
	}
}
