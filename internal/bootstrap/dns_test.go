package bootstrap

import (
	"strings"
	"testing"
)

func TestHostEndpointAndCorefile(t *testing.T) {
	address, err := ParseHostEndpoint("127.0.0.1 localhost\n169.254.1.2 host.containers.internal host.docker.internal\n")
	if err != nil || address != hostAgentIP {
		t.Fatalf("address %q %v", address, err)
	}

	for _, input := range []string{"127.0.0.1 localhost\n", "127.0.0.1 host.containers.internal\n", "169.254.1.2 host.containers.internal\n192.0.2.1 host.containers.internal\n"} {
		if _, err = ParseHostEndpoint(input); err == nil {
			t.Fatalf("accepted %q", input)
		}
	}

	core := ".:53 {\n    errors\n    forward . /etc/resolv.conf\n}\n"

	configured, err := Corefile(core, address)
	if err != nil || !strings.Contains(configured, "169.254.1.2 host.containers.internal") ||
		!strings.Contains(configured, "forward . /etc/resolv.conf") {
		t.Fatalf("configured %q %v", configured, err)
	}

	again, err := Corefile(configured, address)
	if err != nil || again != configured {
		t.Fatalf("not idempotent %q %v", again, err)
	}

	updated, err := Corefile(configured, "169.254.1.3")
	if err != nil || !strings.Contains(updated, "169.254.1.3 host.containers.internal") ||
		strings.Contains(updated, "169.254.1.2 host.containers.internal") {
		t.Fatalf("updated %q %v", updated, err)
	}

	if _, err = Corefile(".:53 {\n hosts /etc/hosts\n}\n", address); err == nil {
		t.Fatal("accepted unmanaged hosts plugin")
	}
}
