package bootstrap

import (
	"strings"
	"testing"
)

const deploymentFixture = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: controller-manager
spec:
  template:
    spec:
      containers:
      - name: manager
        args:
        - --agent-address=old
        - --agent-server-name=old
        - --agent-ca=old
        - --agent-client-cert-dir=old
        volumeMounts:
        - {name: agent-client-certs, mountPath: /tls/agent-client, readOnly: true}
        - {name: agent-ca, mountPath: /tls/agent-ca, readOnly: true}
      volumes:
      - name: agent-client-certs
        secret: {secretName: old}
      - name: agent-ca
        secret: {secretName: old}
`

const webhookFixture = `apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata:
  name: example
webhooks:
- name: validation.example
  clientConfig:
    service:
      name: webhook-service
      namespace: old
`

func TestPatchProviderWithLockedIdentity(t *testing.T) {
	image := "example/provider@sha256:" + strings.Repeat("a", 64)

	deployment, webhooks, err := PatchProvider(
		[]byte(deploymentFixture),
		[]byte(webhookFixture),
		image,
		hostAgentIP,
		hypervisorAgentName,
	)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{image, "--agent-address=169.254.1.2:9444", "k8labs-manager-agent-client", "k8labs-host-agent-ca", "HYPERVISOR_SSH_PUBLIC_KEY_FILE"} {
		if !strings.Contains(string(deployment), want) {
			t.Fatalf("missing %s", want)
		}
	}

	if !strings.Contains(string(webhooks), "hypervisor-system/hypervisor-webhook-serving") ||
		!strings.Contains(string(webhooks), "namespace: hypervisor-system") {
		t.Fatal("webhook not updated")
	}

	again, _, err := PatchProvider(deployment, webhooks, image, hostAgentIP, hypervisorAgentName)
	if err != nil || strings.Count(string(again), "HYPERVISOR_SSH_PUBLIC_KEY_FILE") != 1 {
		t.Fatalf("non-idempotent patch: %v", err)
	}
}

func TestPatchProviderRejectsMissingIdentityOrTLS(t *testing.T) {
	valid := "example/provider@sha256:" + strings.Repeat("a", 64)
	for _, tc := range []struct{ deployment, image, address, name string }{{deploymentFixture, "example/provider:latest", hostAgentIP, hypervisorAgentName}, {deploymentFixture, valid, "127.0.0.1", hypervisorAgentName}, {deploymentFixture, valid, hostAgentIP, "wrong"}, {strings.Replace(deploymentFixture, "--agent-ca=old", "--unrelated=old", 1), valid, hostAgentIP, hypervisorAgentName}, {strings.Replace(deploymentFixture, "agent-ca", "missing-ca", 1), valid, hostAgentIP, hypervisorAgentName}} {
		if _, _, err := PatchProvider([]byte(tc.deployment), []byte(webhookFixture), tc.image, tc.address, tc.name); err == nil {
			t.Fatal("accepted unsafe provider input")
		}
	}
}
