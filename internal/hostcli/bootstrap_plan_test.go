//go:build linux

package hostcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/hostagent"
)

func TestBootstrapPlanFromExplicitFixtures(t *testing.T) {
	creds, err := hostagent.NewCertificates("192.0.2.2", time.Now())
	if err != nil {
		t.Fatal(err)
	}

	_, public, err := hostagent.NewSSHKey()
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	write := func(name string, data []byte) string {
		t.Helper()

		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}

		return path
	}
	deployment := []byte(
		"apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: controller-manager}\nspec:\n  template:\n    spec:\n      containers:\n      - name: manager\n        args: [--agent-address=old, --agent-server-name=old, --agent-ca=old, --agent-client-cert-dir=old]\n        volumeMounts:\n        - {name: agent-client-certs, mountPath: /tls/agent-client, readOnly: true}\n        - {name: agent-ca, mountPath: /tls/agent-ca, readOnly: true}\n      volumes:\n      - {name: agent-client-certs, secret: {secretName: old}}\n      - {name: agent-ca, secret: {secretName: old}}\n",
	)
	webhooks := []byte(
		"apiVersion: admissionregistration.k8s.io/v1\nkind: ValidatingWebhookConfiguration\nmetadata: {name: example}\nwebhooks:\n- name: validation.example\n  clientConfig:\n    service: {name: webhook-service, namespace: old}\n",
	)
	keyPath := write("manager.key", creds.ManagerKey)
	args := []string{
		"cluster",
		"bootstrap-plan",
		"--core-components",
		write("core", []byte("args: [ClusterTopology=false]\n")),
		"--provider-deployment",
		write("deployment", deployment),
		"--provider-webhooks",
		write("webhooks", webhooks),
		"--provider-release",
		write("release", []byte("resources:\n- ../agent\n- ../manager\n")),
		"--corefile",
		write("corefile", []byte(".:53 {\n errors\n forward . /etc/resolv.conf\n}\n")),
		"--ca",
		write("ca", creds.CACert),
		"--manager-cert",
		write("manager.crt", creds.ManagerCert),
		"--manager-key",
		keyPath,
		"--ssh-public-key",
		write("ssh.pub", public),
		"--agent-address",
		"192.0.2.2",
		"--host-endpoint",
		"169.254.1.2",
		"--provider-image",
		"example/provider@sha256:" + strings.Repeat("a", 64),
	}
	probes := &fakeProbes{}

	out, err := execute(t, probes, args...)
	if err != nil || !strings.Contains(out, "4 credential objects") || strings.Contains(out, "PRIVATE KEY") ||
		probes.calls != 0 {
		t.Fatalf("out=%q calls=%d err=%v", out, probes.calls, err)
	}

	if err := os.Chmod(keyPath, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := execute(t, probes, args...); err == nil {
		t.Fatal("exposed private key accepted")
	}

	if _, err := execute(t, probes, dryRunFlag, "cluster", "bootstrap-plan"); err == nil {
		t.Fatal("dry-run fixture read accepted")
	}
}
