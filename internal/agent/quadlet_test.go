package agent

import (
	"os"
	"strings"
	"testing"
)

func TestQuadletMatchesLegacyFixture(t *testing.T) {
	// Captured from the pre-cutover Python-compatible unit fixture.
	raw, err := os.ReadFile("testdata/legacy-quadlet.container")
	if err != nil {
		t.Fatal(err)
	}

	digest := strings.Repeat("0", 64)
	want := strings.Replace(string(raw), "@sha256:abc", "@sha256:"+digest, 1)

	actual, err := RenderQuadlet(
		QuadletInputs{
			Image:           "ghcr.io/example/cluster-api-hypervisor:v0.3.17@sha256:" + digest,
			Address:         "10.89.0.2",
			Root:            "/home/user/.config/k8labs/host-agent",
			RuntimeDir:      "/run/user/1000",
			UnitDir:         "/home/user/.config/systemd/user",
			CloudHypervisor: "/usr/bin/cloud-hypervisor",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if actual != want {
		t.Fatalf("quadlet differs from legacy fixture\ngot:\n%s\nwant:\n%s", actual, want)
	}

	_, err = RenderQuadlet(
		QuadletInputs{
			Image:           "x@sha256:" + digest,
			Address:         "10.89.0.2",
			Root:            "/tmp/bad\nExec=evil",
			RuntimeDir:      "/run/user/1000",
			UnitDir:         "/unit",
			CloudHypervisor: "/bin/ch",
		},
	)
	if err == nil {
		t.Fatal("newline accepted")
	}
}
