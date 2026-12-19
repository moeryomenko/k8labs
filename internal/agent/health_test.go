package agent

import (
	"context"
	"crypto/tls"
	"testing"

	agentv1 "github.com/moeryomenko/cluster-api-hypervisor/api/agent/v1"
	"google.golang.org/protobuf/proto"
)

func TestHealthCapabilityValidation(t *testing.T) {
	valid := agentv1.Capabilities{
		ProtocolMajor:       HostAgentProtocol,
		NodeId:              HostAgentNodeID,
		CloudHypervisor:     "/usr/bin/cloud-hypervisor",
		K8NetdProtocolMajor: K8netdProtocol,
		CanUseKvm:           true,
		CanUseUserDbus:      true,
	}
	if err := ValidateCapabilities(&valid); err != nil {
		t.Fatal(err)
	}

	tests := map[string]func(*agentv1.Capabilities){
		"protocol":          func(c *agentv1.Capabilities) { c.ProtocolMajor++ },
		"node":              func(c *agentv1.Capabilities) { c.NodeId = "other" },
		"hypervisor":        func(c *agentv1.Capabilities) { c.CloudHypervisor = "  " },
		"relative path":     func(c *agentv1.Capabilities) { c.CloudHypervisor = "bin/cloud-hypervisor" },
		"unclean path":      func(c *agentv1.Capabilities) { c.CloudHypervisor = "/usr/../bin/cloud-hypervisor" },
		"control character": func(c *agentv1.Capabilities) { c.CloudHypervisor = "/usr/bin/\x1b[31m" },
		"k8netd":            func(c *agentv1.Capabilities) { c.K8NetdProtocolMajor++ },
		"kvm":               func(c *agentv1.Capabilities) { c.CanUseKvm = false },
		"dbus":              func(c *agentv1.Capabilities) { c.CanUseUserDbus = false },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			candidate := proto.Clone(&valid).(*agentv1.Capabilities)
			change(candidate)

			if err := ValidateCapabilities(candidate); err == nil {
				t.Fatal("accepted incompatible capability")
			}
		})
	}

	if ValidateCapabilities(nil) == nil {
		t.Fatal("accepted missing capabilities")
	}
}

func TestHealthRejectsInvalidEndpointAndTLSBeforeDial(t *testing.T) {
	for _, address := range []string{"localhost:9444", "127.0.0.1:0", "0.0.0.0:9444", "https://127.0.0.1:9444"} {
		if _, err := Health(context.Background(), address, &tls.Config{}); err == nil {
			t.Fatalf("accepted %q", address)
		}
	}

	if _, err := Health(context.Background(), "127.0.0.1:9444", nil); err == nil {
		t.Fatal("accepted nil TLS")
	}
}
