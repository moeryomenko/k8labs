//go:build linux

package hostagent

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/agent"
	"github.com/moeryomenko/k8labs/internal/qcow"
)

func TestFilesystemInstallBackendInPrivateScratch(t *testing.T) {
	dir := t.TempDir()

	root, units := filepath.Join(dir, "agent"), filepath.Join(dir, "units")
	for _, path := range []string{root, units} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	creds, err := NewCertificates(exampleHostIP, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	private, public, err := NewSSHKey()
	if err != nil {
		t.Fatal(err)
	}

	var imageBytes bytes.Buffer

	raw := bytes.Repeat([]byte("r"), 512)
	if err := qcow.Encode(context.Background(), bytes.NewReader(raw), int64(len(raw)), &imageBytes); err != nil {
		t.Fatal(err)
	}

	image, imageHash := artifact(t, dir, "base.qcow2", imageBytes.Bytes())
	firmware, firmwareHash := artifact(t, dir, "firmware", []byte("firmware fixture"))

	lock, err := os.ReadFile("../../versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	lockedImage, err := LockedImage(lock)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := LockedImage([]byte("schema_version: 1\n")); err == nil {
		t.Fatal("invalid lock accepted")
	}

	quadlet := agent.QuadletInputs{
		Image:           lockedImage,
		Root:            root,
		RuntimeDir:      "/run/user/1000",
		UnitDir:         units,
		CloudHypervisor: "/usr/bin/cloud-hypervisor",
	}
	wrong := quadlet

	wrong.Image = "example/provider@sha256:" + strings.Repeat("a", 64)
	if _, err := NewFilesystemBackend(FilesystemInputs{Quadlet: wrong, Lock: lock, SSHPrivate: private, SSHPublic: public, Clock: time.Now}, &unitGuard{}); err == nil {
		t.Fatal("provider image differing from lock accepted")
	}

	plan, err := PlanInstall([]byte(`[{"subnets":[{"subnet":"192.0.2.0/24","gateway":"192.0.2.1"}]}]`), "", quadlet)
	if err != nil {
		t.Fatal(err)
	}

	backend, err := NewFilesystemBackend(
		FilesystemInputs{
			Quadlet:    quadlet,
			Lock:       lock,
			TLS:        creds,
			SSHPrivate: private,
			SSHPublic:  public,
			Artifacts: Input{
				Images:         []Image{{Name: k8labsBaseQcow2File, Source: image, SHA256: imageHash}},
				FirmwareSource: firmware,
				FirmwareSHA256: firmwareHash,
			},
			Clock: time.Now,
		},
		&unitGuard{},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := Install(ctx, plan, backend); err != nil {
		t.Fatal(err)
	}

	unit, err := os.ReadFile(filepath.Join(units, "k8labs-hypervisor-agent.container"))
	if err != nil || string(unit) != plan.Unit {
		t.Fatal("unit missing or changed", err)
	}

	settingsPath := filepath.Join(root, "settings.json")

	settings, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}

	info, err := os.Lstat(settingsPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("settings mode = %v, err = %v", info, err)
	}

	wantSettings := AgentSettings{
		AgentAddress:      plan.Address,
		ServerName:        agent.HostAgentServerName,
		ManagerIdentity:   agent.ManagerIdentity,
		Unit:              filepath.Join(units, "k8labs-hypervisor-agent.container"),
		TLSDir:            filepath.Join(root, "tls"),
		SSHPublicKey:      filepath.Join(root, "ssh", "id_ed25519.pub"),
		ReleaseProxyImage: "",
		SocketRoot:        DefaultSocketRoot,
	}

	parsed, err := ParseAgentSettings(settings)
	if err != nil || parsed != wantSettings {
		t.Fatalf("invalid settings: parsed=%#v err=%v", parsed, err)
	}

	if string(settings) != wantSettings.Render() {
		t.Fatalf("settings bytes = %q, want %q", settings, wantSettings.Render())
	}

	if err := agent.VerifyStaged(ctx, filepath.Join(root, "state")); err != nil {
		t.Fatal(err)
	}

	if err := Install(ctx, plan, backend); err == nil {
		t.Fatal("replayed install overwrote published state")
	}

	partialRoot, partialUnits := filepath.Join(dir, "partial"), filepath.Join(dir, "partial-units")
	for _, path := range []string{partialRoot, partialUnits} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	quadlet.Root, quadlet.UnitDir = partialRoot, partialUnits

	partialPlan, err := PlanInstall([]byte(`[{"subnets":[{"subnet":"192.0.2.0/24","gateway":"192.0.2.1"}]}]`), "", quadlet)
	if err != nil {
		t.Fatal(err)
	}

	partial, err := NewFilesystemBackend(
		FilesystemInputs{
			Quadlet:    quadlet,
			Lock:       lock,
			TLS:        creds,
			SSHPrivate: private,
			SSHPublic:  public,
			Artifacts: Input{
				Images:         []Image{{Name: k8labsBaseQcow2File, Source: image, SHA256: imageHash}},
				FirmwareSource: firmware,
				FirmwareSHA256: strings.Repeat("0", 64),
			},
			Clock: time.Now,
		},
		&unitGuard{},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer partial.Close()

	if err := Install(ctx, partialPlan, partial); err == nil {
		t.Fatal("invalid firmware accepted")
	}

	if _, err := os.Stat(filepath.Join(partialRoot, "tls")); err != nil {
		t.Fatal("completed credentials were not retained")
	}

	if _, err := os.Stat(filepath.Join(partialRoot, "state")); !os.IsNotExist(err) {
		t.Fatal("invalid state was published")
	}

	if _, err := os.Stat(filepath.Join(partialUnits, "k8labs-hypervisor-agent.container")); !os.IsNotExist(err) {
		t.Fatal("unit published after failed staging")
	}

	if err := Install(ctx, partialPlan, partial); err == nil {
		t.Fatal("partial install replay accepted")
	}
}

func TestFilesystemBackendRecordsConfiguredSocketRootAndProxyImage(t *testing.T) {
	lock, err := os.ReadFile("../../versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	lockedImage, err := LockedImage(lock)
	if err != nil {
		t.Fatal(err)
	}

	private, public, err := NewSSHKey()
	if err != nil {
		t.Fatal(err)
	}

	agentRoot := "/root"
	socketRoot := "/tmp/example-socket-root"
	proxyImage := "example/proxy@sha256:" + strings.Repeat("b", 64)
	unitPath := "/units/k8labs-hypervisor-agent.container"

	backend, err := NewFilesystemBackend(
		FilesystemInputs{
			Quadlet:           agent.QuadletInputs{Image: lockedImage, Root: agentRoot},
			Lock:              lock,
			SSHPrivate:        private,
			SSHPublic:         public,
			SocketRoot:        socketRoot,
			ReleaseProxyImage: proxyImage,
			Clock:             time.Now,
		},
		&unitGuard{},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()

	got := backend.settingsDocument(InstallPlan{Address: exampleHostIP}, unitPath)
	want := AgentSettings{
		AgentAddress:      exampleHostIP,
		ServerName:        agent.HostAgentServerName,
		ManagerIdentity:   agent.ManagerIdentity,
		Unit:              unitPath,
		TLSDir:            filepath.Join(agentRoot, "tls"),
		SSHPublicKey:      filepath.Join(agentRoot, "ssh", "id_ed25519.pub"),
		ReleaseProxyImage: proxyImage,
		SocketRoot:        socketRoot,
	}

	if got != want {
		t.Fatalf("settings = %#v, want %#v", got, want)
	}

	parsed, err := ParseAgentSettings([]byte(got.Render()))
	if err != nil || parsed != want {
		t.Fatalf("round trip = %#v, err = %v", parsed, err)
	}
}
