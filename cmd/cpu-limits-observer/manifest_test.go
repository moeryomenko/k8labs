package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/util/yaml"
)

func TestManifestScopeAndGoDeployment(t *testing.T) {
	f, err := os.Open("../../research/cpu-limits/observers/collector-daemonset.yaml")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})

	d := yaml.NewYAMLOrJSONDecoder(f, 4096)
	seen := map[string]bool{}

	for {
		var raw map[string]any
		if err := d.Decode(&raw); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}

		if len(raw) == 0 {
			continue
		}

		kind, _ := raw["kind"].(string)

		meta, _ := raw["metadata"].(map[string]any)
		if meta["namespace"] != "cpu-limits" || kind == "ClusterRole" || kind == "ClusterRoleBinding" {
			t.Fatalf("unsafe scope %s", kind)
		}

		seen[kind] = true

		b, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}

		switch kind {
		case "NetworkPolicy":
			var policy networkingv1.NetworkPolicy
			if err = json.Unmarshal(b, &policy); err != nil {
				t.Fatal(err)
			}

			if policy.Spec.PodSelector.MatchLabels["app.kubernetes.io/name"] != "cpu-limits-collector" ||
				len(policy.Spec.Ingress) != 1 ||
				len(policy.Spec.Ingress[0].From) != 1 ||
				policy.Spec.Ingress[0].From[0].PodSelector == nil ||
				policy.Spec.Ingress[0].From[0].NamespaceSelector != nil ||
				len(policy.Spec.Ingress[0].Ports) != 1 ||
				policy.Spec.Ingress[0].Ports[0].Port == nil ||
				policy.Spec.Ingress[0].Ports[0].Port.IntVal != 9100 {
				t.Fatal("unexpected network policy")
			}
		case "Role":
			var role rbacv1.Role
			if err = json.Unmarshal(b, &role); err != nil {
				t.Fatal(err)
			}

			if len(role.Rules) != 1 || len(role.Rules[0].Resources) != 1 || role.Rules[0].Resources[0] != "pods" ||
				len(role.Rules[0].Verbs) != 1 ||
				role.Rules[0].Verbs[0] != "list" {
				t.Fatal("unexpected RBAC")
			}
		case "DaemonSet":
			var ds appsv1.DaemonSet
			if err = json.Unmarshal(b, &ds); err != nil {
				t.Fatal(err)
			}

			p := ds.Spec.Template.Spec
			if p.NodeSelector["cpu-limits/research"] != "collector" || !p.HostPID || p.HostNetwork || len(p.Containers) != 1 {
				t.Fatal("bad collector scope")
			}

			c := p.Containers[0]
			if !strings.Contains(c.Image, "@sha256:") || c.SecurityContext == nil || c.SecurityContext.Privileged == nil ||
				*c.SecurityContext.Privileged ||
				c.SecurityContext.AllowPrivilegeEscalation == nil ||
				*c.SecurityContext.AllowPrivilegeEscalation {
				t.Fatal("unsafe collector security")
			}

			for _, m := range c.VolumeMounts {
				if !m.ReadOnly {
					t.Fatalf("writable mount %s", m.Name)
				}
			}

			text := strings.Join(c.Command, " ")
			for _, needle := range []string{"cpu-limits-observer", "--inventory", "--run-id", "0.0.0.0:9100", "--allow-pod-network"} {
				if !strings.Contains(text, needle) {
					t.Fatalf("missing %s", needle)
				}
			}

			if strings.Contains(text, "python") {
				t.Fatal("legacy interpreter remains")
			}

			if c.ReadinessProbe == nil || c.ReadinessProbe.HTTPGet == nil || c.ReadinessProbe.HTTPGet.Path != "/readyz" {
				t.Fatal("missing readiness")
			}
		}
	}

	for _, kind := range []string{"ServiceAccount", "Role", "RoleBinding", "DaemonSet", "Service", "NetworkPolicy"} {
		if !seen[kind] {
			t.Fatalf("missing %s", kind)
		}
	}
}
