package bootstrap

import (
	"encoding/json"
	"errors"
	"strings"
)

// ManagerNetworkPolicy renders only the reviewed control-plane egress rules.
func ManagerNetworkPolicy(agentAddress, hostAddress string) ([]byte, error) {
	agent, err := safeAddress(agentAddress)
	if err != nil {
		return nil, err
	}
	host, err := safeAddress(hostAddress)
	if err != nil {
		return nil, err
	}
	policy := map[string]any{"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": map[string]any{"name": "controller-manager", "namespace": "hypervisor-system"}, "spec": map[string]any{"podSelector": map[string]any{"matchLabels": map[string]any{"control-plane": "controller-manager"}}, "policyTypes": []any{"Ingress", "Egress"}, "ingress": []any{map[string]any{"ports": []any{map[string]any{"protocol": "TCP", "port": 9443}}}}, "egress": []any{map[string]any{"to": []any{map[string]any{"ipBlock": map[string]any{"cidr": agent.String() + "/32"}}}, "ports": []any{map[string]any{"protocol": "TCP", "port": 9444}}}, map[string]any{"to": []any{map[string]any{"ipBlock": map[string]any{"cidr": host.String() + "/32"}}}, "ports": []any{map[string]any{"protocol": "TCP", "port": 20000, "endPort": 21000}}}, map[string]any{"to": []any{map[string]any{"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": "kube-system"}}, "podSelector": map[string]any{"matchLabels": map[string]any{"k8s-app": "kube-dns"}}}}, "ports": []any{map[string]any{"protocol": "UDP", "port": 53}, map[string]any{"protocol": "TCP", "port": 53}}}, map[string]any{"ports": []any{map[string]any{"protocol": "TCP", "port": 443}, map[string]any{"protocol": "TCP", "port": 6443}}}}}}
	return json.Marshal(policy)
}

// FilterRelease removes the in-cluster agent from the isolated release copy.
func FilterRelease(raw []byte) ([]byte, error) {
	lines := strings.Split(string(raw), "\n")
	found := 0
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) == "- ../agent" {
			found++
			continue
		}
		out = append(out, line)
	}
	if found != 1 {
		return nil, errors.New("expected one agent resource in provider release")
	}
	return []byte(strings.Join(out, "\n")), nil
}
